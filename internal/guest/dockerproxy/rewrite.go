package dockerproxy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const maxPortBindings = 4096

type rawObject map[string]jsontext.Value

type createRequest struct {
	original     []byte
	root         rawObject
	hostConfig   rawObject
	portBindings rawObject
	bindingLists map[string][]rawObject
	bindings     []createBinding
	exposedPorts map[string]struct{}
	image        string
	publishAll   bool
	warnings     []string
}

type createBinding struct {
	portKey       string
	object        rawObject
	protocol      guestapi.PortProtocol
	containerPort uint16
	requestedPort uint16
}

func decodeCreateRequest(body []byte) (*createRequest, error) {
	root, err := decodeObject(body, "ContainerCreate request")
	if err != nil {
		return nil, err
	}

	request := &createRequest{
		original:     slices.Clone(body),
		root:         root,
		hostConfig:   make(rawObject),
		portBindings: make(rawObject),
		bindingLists: make(map[string][]rawObject),
		bindings:     nil,
		exposedPorts: make(map[string]struct{}),
		image:        "",
		publishAll:   false,
		warnings:     nil,
	}

	if raw, ok := root["Image"]; ok {
		if err := json.Unmarshal(raw, &request.image); err != nil {
			return nil, fmt.Errorf("ContainerCreate Image must be a string: %w", err)
		}
	}

	if raw, ok := root["ExposedPorts"]; ok && !isNull(raw) {
		exposed, err := decodeObject(raw, "ContainerCreate ExposedPorts")
		if err != nil {
			return nil, err
		}

		for portKey := range exposed {
			request.exposedPorts[portKey] = struct{}{}
		}
	}

	if raw, ok := root["HostConfig"]; ok && !isNull(raw) {
		request.hostConfig, err = decodeObject(raw, "ContainerCreate HostConfig")
		if err != nil {
			return nil, err
		}
	}

	if raw, ok := request.hostConfig["PublishAllPorts"]; ok && !isNull(raw) {
		if err := json.Unmarshal(raw, &request.publishAll); err != nil {
			return nil, fmt.Errorf("ContainerCreate PublishAllPorts must be a boolean: %w", err)
		}
	}

	if raw, ok := request.hostConfig["PortBindings"]; ok && !isNull(raw) {
		request.portBindings, err = decodeObject(raw, "ContainerCreate PortBindings")
		if err != nil {
			return nil, err
		}
	}

	portKeys := make([]string, 0, len(request.portBindings))
	for portKey := range request.portBindings {
		portKeys = append(portKeys, portKey)
	}

	slices.Sort(portKeys)

	for _, portKey := range portKeys {
		if err := request.decodeBindings(portKey, request.portBindings[portKey]); err != nil {
			return nil, err
		}
	}

	return request, nil
}

func (request *createRequest) decodeBindings(portKey string, raw jsontext.Value) error {
	if isNull(raw) {
		request.bindingLists[portKey] = nil

		return nil
	}

	var bindings []jsontext.Value
	if err := json.Unmarshal(raw, &bindings); err != nil {
		return fmt.Errorf("ContainerCreate binding %q must be an array: %w", portKey, err)
	}

	objects := make([]rawObject, 0, len(bindings))
	for index, binding := range bindings {
		object, err := decodeObject(binding, fmt.Sprintf("ContainerCreate binding %q[%d]", portKey, index))
		if err != nil {
			return err
		}

		if err := request.addBinding(portKey, object); err != nil {
			return fmt.Errorf("ContainerCreate binding %q[%d]: %w", portKey, index, err)
		}

		objects = append(objects, object)
	}

	request.bindingLists[portKey] = objects

	return nil
}

func (request *createRequest) addBinding(portKey string, object rawObject) error {
	if len(request.bindings) >= maxPortBindings {
		return fmt.Errorf("more than %d port bindings", maxPortBindings)
	}

	containerPort, protocol, err := parsePortKey(portKey)
	if err != nil {
		return err
	}

	hostIP, err := optionalString(object, "HostIp")
	if err != nil {
		return err
	}

	if hostIP != "" {
		address, err := netip.ParseAddr(hostIP)
		if err != nil {
			return fmt.Errorf("HostIp %q is not an IP address: %w", hostIP, err)
		}

		if !address.Unmap().IsLoopback() {
			request.warnings = appendUnique(
				request.warnings,
				fmt.Sprintf("sbxr rewrote host IP %q to physical-host loopback", hostIP),
			)
		}

		object["HostIp"] = mustMarshal("")
	}

	hostPort, err := optionalString(object, "HostPort")
	if err != nil {
		return err
	}

	requestedPort := uint16(0)

	if hostPort != "" && hostPort != "0" {
		port, err := strconv.ParseUint(hostPort, 10, 16)
		if err != nil || port == 0 {
			return fmt.Errorf("HostPort %q is not a port from 1 through 65535", hostPort)
		}

		requestedPort = uint16(port)
	}

	request.bindings = append(request.bindings, createBinding{
		portKey:       portKey,
		object:        object,
		protocol:      protocol,
		containerPort: containerPort,
		requestedPort: requestedPort,
	})

	return nil
}

func (request *createRequest) expandPublishedPorts(imagePorts []string) error {
	if !request.publishAll {
		return nil
	}

	for _, portKey := range imagePorts {
		request.exposedPorts[portKey] = struct{}{}
	}

	portKeys := make([]string, 0, len(request.exposedPorts))
	for portKey := range request.exposedPorts {
		portKeys = append(portKeys, portKey)
	}

	slices.Sort(portKeys)

	for _, portKey := range portKeys {
		if len(request.bindingLists[portKey]) > 0 {
			continue
		}

		object := rawObject{
			"HostIp":   mustMarshal(""),
			"HostPort": mustMarshal(""),
		}
		if err := request.addBinding(portKey, object); err != nil {
			return fmt.Errorf("publish exposed port %q: %w", portKey, err)
		}

		request.bindingLists[portKey] = []rawObject{object}
	}

	request.hostConfig["PublishAllPorts"] = mustMarshal(false)

	return nil
}

func (request *createRequest) portRequests() []guestapi.PortRequest {
	ports := make([]guestapi.PortRequest, 0, len(request.bindings))
	for _, binding := range request.bindings {
		ports = append(ports, guestapi.PortRequest{
			Protocol:          binding.protocol,
			ContainerPort:     binding.containerPort,
			RequestedHostPort: binding.requestedPort,
		})
	}

	return ports
}

func (request *createRequest) marshal(admitted []guestapi.AdmittedPort) ([]byte, error) {
	if len(request.bindings) == 0 && !request.publishAll {
		return slices.Clone(request.original), nil
	}

	if len(admitted) != len(request.bindings) {
		return nil, fmt.Errorf(
			"physical host admitted %d ports for %d requests",
			len(admitted),
			len(request.bindings),
		)
	}

	for index, binding := range request.bindings {
		port := admitted[index]
		if port.Protocol != binding.protocol || port.ContainerPort != binding.containerPort {
			return nil, fmt.Errorf(
				"admitted port %d is %d/%s, want %d/%s",
				index,
				port.ContainerPort,
				port.Protocol,
				binding.containerPort,
				binding.protocol,
			)
		}

		if port.HostPort == 0 {
			return nil, fmt.Errorf("admitted port %d has zero host port", index)
		}

		binding.object["HostIp"] = mustMarshal("")
		binding.object["HostPort"] = mustMarshal(strconv.FormatUint(uint64(port.HostPort), 10))
	}

	for portKey, bindings := range request.bindingLists {
		request.portBindings[portKey] = mustMarshal(bindings)
	}

	request.hostConfig["PortBindings"] = mustMarshal(request.portBindings)
	request.root["HostConfig"] = mustMarshal(request.hostConfig)

	body, err := json.Marshal(request.root)
	if err != nil {
		return nil, fmt.Errorf("marshal rewritten ContainerCreate request: %w", err)
	}

	return body, nil
}

func parsePortKey(portKey string) (uint16, guestapi.PortProtocol, error) {
	portText, protocolText, ok := strings.Cut(portKey, "/")
	if !ok || portText == "" || protocolText == "" || strings.Contains(protocolText, "/") {
		return 0, "", fmt.Errorf("port key %q must have the form port/protocol", portKey)
	}

	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return 0, "", fmt.Errorf("container port %q is not from 1 through 65535", portText)
	}

	protocol := guestapi.PortProtocol(protocolText)
	switch protocol {
	case guestapi.PortProtocolTCP, guestapi.PortProtocolUDP:
	default:
		return 0, "", fmt.Errorf("port protocol %q is not tcp or udp", protocol)
	}

	return uint16(port), protocol, nil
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

func optionalString(object rawObject, name string) (string, error) {
	raw, ok := object[name]
	if !ok || isNull(raw) {
		return "", nil
	}

	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string: %w", name, err)
	}

	return value, nil
}

func appendUnique(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}

	return append(values, value)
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
