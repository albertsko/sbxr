package trust

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

const (
	trustLabel        = "dev.sbxr.ca-trust"
	skipReasonImage   = "set by image"
	skipReasonRequest = "set by ContainerCreate request"
)

var (
	bundleVariables = []string{
		"SSL_CERT_FILE",
		"REQUESTS_CA_BUNDLE",
		"CURL_CA_BUNDLE",
		"PIP_CERT",
		"GIT_SSL_CAINFO",
		"AWS_CA_BUNDLE",
		"CARGO_HTTP_CAINFO",
	}
	certificateVariables = []string{
		"NODE_EXTRA_CA_CERTS",
		"DENO_CERT",
	}
)

type rawObject map[string]jsontext.Value

type createDocument struct {
	root       rawObject
	hostConfig rawObject
	image      string
}

func decodeCreateDocument(body []byte) (*createDocument, error) {
	root, err := decodeObject(body, "ContainerCreate request")
	if err != nil {
		return nil, err
	}

	image, err := requiredString(root, "Image")
	if err != nil {
		return nil, err
	}

	hostConfig := make(rawObject)
	if raw, ok := root["HostConfig"]; ok && !isNull(raw) {
		hostConfig, err = decodeObject(raw, "ContainerCreate HostConfig")
		if err != nil {
			return nil, err
		}
	}

	return &createDocument{
		root:       root,
		hostConfig: hostConfig,
		image:      image,
	}, nil
}

func (document *createDocument) imageReference() string {
	return document.image
}

func (document *createDocument) pinImage(imageID string) {
	document.root["Image"] = mustMarshal(imageID)
}

func (document *createDocument) injectEnabled(defaultValue bool) (bool, error) {
	raw, ok := document.root["Labels"]
	if !ok || isNull(raw) {
		return defaultValue, nil
	}

	var labels map[string]string
	if err := json.Unmarshal(raw, &labels); err != nil {
		return false, fmt.Errorf("ContainerCreate Labels must contain strings: %w", err)
	}

	value, ok := labels[trustLabel]
	if !ok {
		return defaultValue, nil
	}

	switch value {
	case "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, errors.New("ContainerCreate dev.sbxr.ca-trust label must be on or off")
	}
}

func (document *createDocument) injectTrust(
	bundlePath string,
	imageEnv []string,
	generation uint64,
) (bundleRecord, error) {
	if err := document.rejectMountConflict(); err != nil {
		return bundleRecord{}, err
	}

	binds, err := optionalStringSlice(document.hostConfig, "Binds")
	if err != nil {
		return bundleRecord{}, err
	}

	binds = append(binds, bundlePath+":"+containerMountPath+":ro")
	document.hostConfig["Binds"] = mustMarshal(binds)

	requestEnv, err := optionalStringSlice(document.root, "Env")
	if err != nil {
		return bundleRecord{}, err
	}

	requestNames := environmentNames(requestEnv)
	imageNames := environmentNames(imageEnv)
	report := bundleRecord{
		Token:      "",
		Generation: generation,
		Injected:   nil,
		Skipped:    make(map[string]string),
	}

	for _, variable := range bundleVariables {
		requestEnv = appendTrustEnvironment(
			requestEnv,
			requestNames,
			imageNames,
			variable,
			containerMountPath+"/ca-bundle.pem",
			&report,
		)
	}

	for _, variable := range certificateVariables {
		requestEnv = appendTrustEnvironment(
			requestEnv,
			requestNames,
			imageNames,
			variable,
			containerMountPath+"/ca.pem",
			&report,
		)
	}

	document.root["Env"] = mustMarshal(requestEnv)
	document.root["HostConfig"] = mustMarshal(document.hostConfig)

	return report, nil
}

func appendTrustEnvironment(
	environment []string,
	requestNames, imageNames map[string]struct{},
	name, value string,
	report *bundleRecord,
) []string {
	if _, ok := requestNames[name]; ok {
		report.Skipped[name] = skipReasonRequest

		return environment
	}

	if _, ok := imageNames[name]; ok {
		report.Skipped[name] = skipReasonImage

		return environment
	}

	report.Injected = append(report.Injected, name)

	return append(environment, name+"="+value)
}

func (document *createDocument) rejectMountConflict() error {
	if err := document.rejectBindConflict(); err != nil {
		return err
	}

	if err := document.rejectStructuredMountConflict(); err != nil {
		return err
	}

	if err := document.rejectTmpfsConflict(); err != nil {
		return err
	}

	return document.rejectVolumeConflict()
}

func (document *createDocument) rejectBindConflict() error {
	binds, err := optionalStringSlice(document.hostConfig, "Binds")
	if err != nil {
		return err
	}

	for _, bind := range binds {
		destination := bindDestination(bind)
		if conflictsWithTrustMount(destination) {
			return errors.New("ContainerCreate mount conflicts with /run/sbxr")
		}
	}

	return nil
}

func (document *createDocument) rejectStructuredMountConflict() error {
	if raw, ok := document.hostConfig["Mounts"]; ok && !isNull(raw) {
		var mounts []rawObject
		if err := json.Unmarshal(raw, &mounts); err != nil {
			return fmt.Errorf("ContainerCreate Mounts must be objects: %w", err)
		}

		for _, mount := range mounts {
			target, err := optionalString(mount, "Target")
			if err != nil {
				return err
			}

			if conflictsWithTrustMount(target) {
				return errors.New("ContainerCreate mount conflicts with /run/sbxr")
			}
		}
	}

	return nil
}

func (document *createDocument) rejectTmpfsConflict() error {
	raw, ok := document.hostConfig["Tmpfs"]
	if ok && !isNull(raw) {
		var destinations map[string]jsontext.Value
		if err := json.Unmarshal(raw, &destinations); err != nil {
			return fmt.Errorf("ContainerCreate Tmpfs must be an object: %w", err)
		}

		for destination := range destinations {
			if conflictsWithTrustMount(destination) {
				return errors.New("ContainerCreate mount conflicts with /run/sbxr")
			}
		}
	}

	return nil
}

func (document *createDocument) rejectVolumeConflict() error {
	if raw, ok := document.root["Volumes"]; ok && !isNull(raw) {
		var volumes map[string]jsontext.Value
		if err := json.Unmarshal(raw, &volumes); err != nil {
			return fmt.Errorf("ContainerCreate Volumes must be an object: %w", err)
		}

		for destination := range volumes {
			if conflictsWithTrustMount(destination) {
				return errors.New("ContainerCreate mount conflicts with /run/sbxr")
			}
		}
	}

	return nil
}

func (document *createDocument) marshal() ([]byte, error) {
	body, err := json.Marshal(document.root)
	if err != nil {
		return nil, fmt.Errorf("marshal rewritten ContainerCreate request: %w", err)
	}

	return body, nil
}

func bindDestination(bind string) string {
	parts := strings.Split(bind, ":")
	if len(parts) < 2 {
		return ""
	}

	if len(parts) == 2 {
		return parts[1]
	}

	return parts[len(parts)-2]
}

func conflictsWithTrustMount(destination string) bool {
	if !path.IsAbs(destination) {
		return false
	}

	destination = path.Clean(destination)

	return destination == containerMountPath ||
		strings.HasPrefix(destination, containerMountPath+"/") ||
		strings.HasPrefix(containerMountPath, destination+"/")
}

func environmentNames(environment []string) map[string]struct{} {
	names := make(map[string]struct{}, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		names[name] = struct{}{}
	}

	return names
}

func decodeObject(raw []byte, description string) (rawObject, error) {
	var object rawObject
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object: %w", description, err)
	}

	if object == nil {
		return nil, fmt.Errorf("%s must be a JSON object", description)
	}

	return object, nil
}

func requiredString(object rawObject, name string) (string, error) {
	value, err := optionalString(object, name)
	if err != nil {
		return "", err
	}

	if value == "" {
		return "", fmt.Errorf("ContainerCreate %s must be a nonempty string", name)
	}

	return value, nil
}

func optionalString(object rawObject, name string) (string, error) {
	raw, ok := object[name]
	if !ok || isNull(raw) {
		return "", nil
	}

	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("ContainerCreate %s must be a string: %w", name, err)
	}

	return value, nil
}

func optionalStringSlice(object rawObject, name string) ([]string, error) {
	raw, ok := object[name]
	if !ok || isNull(raw) {
		return nil, nil
	}

	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("ContainerCreate %s must contain strings: %w", name, err)
	}

	return slices.Clone(values), nil
}

func isNull(raw []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func mustMarshal(value any) jsontext.Value {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(errors.New("marshal built-in JSON value"))
	}

	return jsontext.Value(encoded)
}
