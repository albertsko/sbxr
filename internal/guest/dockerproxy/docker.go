package dockerproxy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
)

type dockerCallError struct {
	status  int
	message string
}

func (err *dockerCallError) Error() string {
	return err.message
}

func (proxy *Proxy) inspectImagePorts(
	ctx context.Context,
	version string,
	image string,
) ([]string, error) {
	if image == "" {
		return nil, &dockerCallError{
			status:  http.StatusBadRequest,
			message: "PublishAllPorts needs a ContainerCreate Image",
		}
	}

	response, err := proxy.internalGet(ctx, version+"/images/"+image+"/json", nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return nil, fmt.Errorf("read Docker image metadata: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, dockerResponseError(response.StatusCode, body)
	}

	var metadata struct {
		Config *struct {
			ExposedPorts map[string]jsontext.Value `json:"ExposedPorts"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return nil, fmt.Errorf("decode Docker image metadata: %w", err)
	}

	if metadata.Config == nil {
		return nil, nil
	}

	ports := make([]string, 0, len(metadata.Config.ExposedPorts))
	for port := range metadata.Config.ExposedPorts {
		ports = append(ports, port)
	}

	return ports, nil
}

func (proxy *Proxy) inspectContainerID(
	ctx context.Context,
	version string,
	container string,
) (string, error) {
	response, err := proxy.internalGet(ctx, version+"/containers/"+container+"/json", nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return "", fmt.Errorf("read Docker container metadata: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", nil
	}

	var metadata struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return "", fmt.Errorf("decode Docker container metadata: %w", err)
	}

	return metadata.ID, nil
}

func (proxy *Proxy) internalGet(
	ctx context.Context,
	path string,
	query url.Values,
) (*http.Response, error) {
	requestURL := new(url.URL)
	requestURL.Scheme = dockerURLScheme
	requestURL.Host = dockerURLHost
	requestURL.Path = path
	requestURL.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create Docker metadata request: %w", err)
	}

	response, err := proxy.transport.RoundTrip(request)
	if err != nil {
		return nil, fmt.Errorf("call Docker Engine metadata API: %w", err)
	}

	return response, nil
}

func readBoundedResponse(response *http.Response, limit int64) ([]byte, error) {
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}

	return body, nil
}

func dockerResponseError(status int, body []byte) error {
	var dockerError dockerErrorBody
	if err := json.Unmarshal(body, &dockerError); err == nil && dockerError.Message != "" {
		return &dockerCallError{status: status, message: dockerError.Message}
	}

	return &dockerCallError{
		status:  status,
		message: "Docker Engine returned " + strconv.Itoa(status),
	}
}

func writeDockerCallError(writer http.ResponseWriter, err error) {
	if callErr, ok := errors.AsType[*dockerCallError](err); ok {
		writeDockerError(writer, callErr.status, callErr.message)

		return
	}

	writeDockerError(writer, http.StatusBadGateway, err.Error())
}

func writeBufferedResponse(writer http.ResponseWriter, response *http.Response, body []byte) {
	copyHeaders(writer.Header(), response.Header)
	writer.Header().Del("Transfer-Encoding")
	writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writer.WriteHeader(response.StatusCode)
	_, _ = writer.Write(body)
}

func (proxy *Proxy) copyResponse(
	writer http.ResponseWriter,
	request *http.Request,
	response *http.Response,
) {
	defer func() { _ = response.Body.Close() }()

	copyHeaders(writer.Header(), response.Header)
	writer.WriteHeader(response.StatusCode)

	if _, err := io.Copy(writer, response.Body); err != nil && request.Context().Err() == nil {
		proxy.logger.DebugContext(request.Context(), "copy Docker response", logKeyError, err)
	}
}

func copyHeaders(destination, source http.Header) {
	headers := source.Clone()
	removeHopHeaders(headers)

	maps.Copy(destination, headers)
}
