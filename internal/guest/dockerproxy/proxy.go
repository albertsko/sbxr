// Package dockerproxy proxies Docker Engine API requests inside an sbxr guest.
package dockerproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	defaultDockerSocket  = "/run/sbxr/dockerd.sock"
	defaultMaxCreateBody = 4 << 20
	maxMetadataBody      = 4 << 20
	maxCreateResponse    = 1 << 20
	cleanupTimeout       = 10 * time.Second
	readHeaderTimeout    = 10 * time.Second
	idleTimeout          = 2 * time.Minute
	dockerDialTimeout    = 10 * time.Second
	logKeyError          = "err"
	logKeyMethod         = "method"
	logKeyPath           = "path"
	dockerURLScheme      = "http"
	dockerURLHost        = "docker"
)

// Options contains plain Docker proxy runtime options.
type Options struct {
	DockerSocket  string
	HostClient    *hostclient.Client
	Logger        *slog.Logger
	MaxCreateBody int64
}

// Proxy forwards Docker Engine API requests and mediates published ports.
type Proxy struct {
	activity      *activityObserver
	replay        *replayGuard
	dockerSocket  string
	inventoryRoot string
	hostClient    *hostclient.Client
	logger        *slog.Logger
	maxCreateBody int64
	trust         *trust.Manager
	transport     *http.Transport
	reverse       *httputil.ReverseProxy

	tunnelsMu sync.Mutex
	closing   bool
	tunnels   map[*proxyTunnel]struct{}
	tunnelsWG sync.WaitGroup
}

type serverContextKey struct{}

// New returns a Docker API proxy.
func New(options Options) (*Proxy, error) {
	return newProxy(options, nil)
}

// NewWithTrust returns a Docker API proxy that injects and tracks public container trust.
func NewWithTrust(options Options, manager *trust.Manager) (*Proxy, error) {
	if manager == nil {
		return nil, errors.New("docker proxy needs a container trust manager")
	}

	return newProxy(options, manager)
}

func newProxy(options Options, manager *trust.Manager) (*Proxy, error) {
	if options.DockerSocket == "" {
		options.DockerSocket = defaultDockerSocket
	}

	if options.HostClient == nil {
		return nil, errors.New("docker proxy needs a physical-host guest API client")
	}

	if options.Logger == nil {
		options.Logger = slog.New(slog.DiscardHandler)
	}

	if options.MaxCreateBody <= 0 {
		options.MaxCreateBody = defaultMaxCreateBody
	}

	proxy := &Proxy{
		activity:      newObserver(),
		replay:        nil,
		dockerSocket:  options.DockerSocket,
		inventoryRoot: "/",
		hostClient:    options.HostClient,
		logger:        options.Logger,
		maxCreateBody: options.MaxCreateBody,
		trust:         manager,
		transport:     nil,
		reverse:       nil,
		tunnelsMu:     sync.Mutex{},
		closing:       false,
		tunnels:       make(map[*proxyTunnel]struct{}),
		tunnelsWG:     sync.WaitGroup{},
	}
	if manager != nil {
		proxy.replay = newReplayGuard()
	}

	proxy.transport = proxy.newTransport()
	proxy.reverse = new(httputil.ReverseProxy)
	proxy.reverse.Rewrite = func(request *httputil.ProxyRequest) {
		request.Out.URL.Scheme = dockerURLScheme
		request.Out.URL.Host = dockerURLHost
		request.Out.Host = request.In.Host
	}
	proxy.reverse.Transport = proxy.transport
	proxy.reverse.FlushInterval = -1
	proxy.reverse.ErrorHandler = proxy.reverseProxyError

	return proxy, nil
}

// Serve serves all listeners until ctx ends or one listener fails.
func (proxy *Proxy) Serve(ctx context.Context, listeners ...net.Listener) error {
	if len(listeners) == 0 {
		return errors.New("docker proxy needs at least one listener")
	}

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	servers := make([]*http.Server, 0, len(listeners))
	results := make(chan error, len(listeners)+1)
	baseCtx := context.WithValue(serveCtx, serverContextKey{}, serveCtx)

	var serversWG sync.WaitGroup

	if proxy.trust != nil {
		if err := proxy.activity.beginAdmission(filepath.Dir(proxy.dockerSocket)); err != nil {
			return err
		}

		serversWG.Go(func() { results <- proxy.serveObservation(serveCtx) })
	}

	for _, listener := range listeners {
		if listener.Addr().Network() == "vsock" {
			listener = guestListener{listener}
		}

		server := new(http.Server)
		server.Handler = proxy
		server.ConnContext = withClientConnection
		server.ConnState = proxy.activity.connection
		server.ReadHeaderTimeout = readHeaderTimeout
		server.IdleTimeout = idleTimeout
		server.MaxHeaderBytes = 1 << 20
		server.BaseContext = func(net.Listener) context.Context {
			return baseCtx
		}
		servers = append(servers, server)

		serversWG.Go(func() {
			results <- server.Serve(listener)
		})
	}

	var watcherWG sync.WaitGroup
	watcherWG.Go(func() {
		if err := proxy.reconcilePorts(serveCtx); err != nil {
			proxy.logger.DebugContext(
				serveCtx,
				"reconcile published ports on Docker proxy start",
				logKeyError,
				err,
			)
		}

		proxy.watchEventEpochs(serveCtx, proxy.replay)
	})

	var firstError error
	select {
	case <-ctx.Done():
	case firstError = <-results:
	}

	cancel()
	proxy.beginTunnelShutdown()

	for _, server := range servers {
		if err := server.Close(); err != nil {
			firstError = errors.Join(firstError, fmt.Errorf("close Docker proxy server: %w", err))
		}
	}

	serversWG.Wait()
	watcherWG.Wait()
	proxy.tunnelsWG.Wait()
	proxy.transport.CloseIdleConnections()

	close(results)

	for err := range results {
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			continue
		}

		firstError = errors.Join(firstError, err)
	}

	if ctx.Err() != nil {
		return nil
	}

	if firstError != nil {
		return fmt.Errorf("serve Docker proxy: %w", firstError)
	}

	return nil
}

// ServeHTTP forwards one Docker Engine API request.
func (proxy *Proxy) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	class := classifyRequest(request)

	release, admitted := proxy.activity.beginRequest(class)
	if !admitted {
		writeDockerError(writer, http.StatusServiceUnavailable, "public admission was committed closed")
		return
	}
	defer release()

	if class == requestMetadata {
		// Exact metadata routes are ordinary HTTP even if a resource name ends in "/events".
		proxy.forwardHTTP(writer, request)
		return
	}

	if end := proxy.activity.trackStream(request); end != nil {
		defer end()
	}

	if isUpgradeRequest(request) || isStreamRequest(request) {
		request, finish := detachRequestCancellation(request)
		defer finish()

		proxy.serveTunnel(writer, request)

		return
	}

	if version, ok := createRoute(request); ok {
		request, finish := detachRequestCancellation(request)
		defer finish()

		proxy.serveCreate(writer, request, version)

		return
	}

	if version, container, ok := deleteRoute(request); ok {
		request, finish := detachRequestCancellation(request)
		defer finish()

		proxy.serveDelete(writer, request, version, container)

		return
	}

	proxy.forwardHTTP(writer, request)
}

func (proxy *Proxy) forwardHTTP(writer http.ResponseWriter, request *http.Request) {
	request, finish := forwardRequest(request)
	defer finish()

	proxy.reverse.ServeHTTP(writer, request)
}

func (proxy *Proxy) serveCreate(
	writer http.ResponseWriter,
	request *http.Request,
	version string,
) {
	request.Body = http.MaxBytesReader(writer, request.Body, proxy.maxCreateBody)

	body, err := io.ReadAll(request.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeDockerError(writer, http.StatusRequestEntityTooLarge, "ContainerCreate request body is too large")

			return
		}

		writeDockerError(writer, http.StatusBadRequest, "read ContainerCreate request: "+err.Error())

		return
	}

	if err := rejectPrivateBindSources(body); err != nil {
		writeDockerError(writer, http.StatusBadRequest, err.Error())

		return
	}

	unlock, err := proxy.lockTrustLifecycle(request.Context())
	if err != nil {
		writeDockerError(writer, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer unlock()

	proxy.createContainer(writer, request, version, body, unlock)
}

func (proxy *Proxy) createContainer(
	writer http.ResponseWriter,
	request *http.Request,
	version string,
	body []byte,
	unlock func(),
) {
	body, trustToken, err := proxy.prepareTrust(request.Context(), body)
	if err != nil {
		writeTrustPrepareError(writer, err)

		return
	}

	trustAbort := trustToken != ""

	abortTrust := func() {
		if trustAbort {
			proxy.abortTrust(request.Context(), trustToken)

			trustAbort = false
		}
	}
	defer abortTrust()

	create, err := decodeCreateRequest(body)
	if err != nil {
		writeDockerError(writer, http.StatusBadRequest, err.Error())

		return
	}

	if create.publishAll {
		imagePorts, err := proxy.inspectImagePorts(request.Context(), version, create.image)
		if err != nil {
			writeDockerCallError(writer, err)

			return
		}

		if err := create.expandPublishedPorts(imagePorts); err != nil {
			writeDockerError(writer, http.StatusBadRequest, err.Error())

			return
		}
	}

	requestID, admitted, admissionOpen, err := proxy.admitCreatePorts(
		request.Context(),
		create.portRequests(),
	)
	if err != nil {
		writeAdmissionError(writer, err)

		return
	}

	defer func() {
		if admissionOpen {
			proxy.abortAdmission(request.Context(), requestID)
		}
	}()

	rewritten, err := create.marshal(admitted)
	if err != nil {
		writeDockerError(writer, http.StatusBadGateway, err.Error())

		return
	}

	response, err := proxy.roundTrip(request, rewritten)
	if err != nil {
		trustAbort = false // Docker may have created the container before the response was lost.

		writeDockerError(writer, http.StatusBadGateway, "forward ContainerCreate: "+err.Error())

		return
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if admissionOpen {
			proxy.abortAdmission(request.Context(), requestID)

			admissionOpen = false
		}

		abortTrust()
		unlock()
		proxy.copyResponse(writer, request, response)

		return
	}

	// A successful status means Docker created the container even if its response is lost or malformed.
	trustAbort = false

	if !admissionOpen && trustToken == "" && len(create.warnings) == 0 {
		unlock()
		proxy.copyResponse(writer, request, response)

		return
	}

	responseBody, err := readBoundedResponse(response, maxCreateResponse)
	if err != nil {
		writeDockerError(writer, http.StatusBadGateway, "read ContainerCreate response: "+err.Error())

		return
	}

	containerID, responseBody, err := addCreateWarnings(responseBody, create.warnings)
	if err != nil {
		writeDockerError(writer, http.StatusBadGateway, err.Error())

		return
	}

	if admissionOpen {
		cleanupCtx, cancel := detachedTimeout(request.Context())
		err = proxy.hostClient.Commit(cleanupCtx, guestapi.PortsCommitRequest{
			RequestID:   requestID,
			ContainerID: containerID,
		})

		cancel()

		if err != nil {
			writeDockerError(writer, http.StatusBadGateway, "commit published ports: "+err.Error())

			return
		}

		admissionOpen = false
	}

	if err := proxy.commitTrust(request.Context(), trustToken, containerID); err != nil {
		writeDockerError(writer, http.StatusBadGateway, "commit container trust: "+err.Error())

		return
	}

	unlock()
	writeBufferedResponse(writer, response, responseBody)
}

func (proxy *Proxy) serveDelete(
	writer http.ResponseWriter,
	request *http.Request,
	version string,
	container string,
) {
	unlock, err := proxy.lockTrustLifecycle(request.Context())
	if err != nil {
		writeDockerError(writer, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer unlock()

	containerID, err := proxy.inspectContainerID(request.Context(), version, container)
	if err != nil {
		writeDockerCallError(writer, err)

		return
	}

	response, err := proxy.roundTrip(request, nil)
	if err != nil {
		writeDockerError(writer, http.StatusBadGateway, "forward ContainerDelete: "+err.Error())

		return
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		unlock()
		proxy.copyResponse(writer, request, response)

		return
	}

	if containerID == "" {
		containerID = container
	}

	cleanupCtx, cancel := detachedTimeout(request.Context())
	defer cancel()

	if err := proxy.hostClient.Release(cleanupCtx, guestapi.PortsReleaseRequest{
		ContainerID: containerID,
	}); err != nil {
		proxy.logger.WarnContext(
			cleanupCtx,
			"release published ports after container deletion",
			logKeyError,
			err,
		)
	}

	if proxy.trust != nil {
		if err := proxy.trust.Remove(cleanupCtx, containerID); err != nil {
			_ = response.Body.Close()

			writeDockerError(writer, http.StatusBadGateway, "remove container trust: "+err.Error())

			return
		}
	}

	unlock()
	proxy.copyResponse(writer, request, response)
}

// Unlock before streaming a response to the public client; the deferred call covers early failures.
func (proxy *Proxy) lockTrustLifecycle(ctx context.Context) (func(), error) {
	if proxy.trust == nil {
		return func() {}, nil
	}

	unlock, err := proxy.trust.LockContainerLifecycle(ctx)
	if err != nil {
		return nil, fmt.Errorf("serialize container trust: %w", err)
	}

	return sync.OnceFunc(unlock), nil
}

func (proxy *Proxy) newTransport() *http.Transport {
	transport := new(http.Transport)
	transport.DialContext = proxy.dialDocker
	transport.ForceAttemptHTTP2 = false
	transport.DisableCompression = true
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 100
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 0
	transport.ResponseHeaderTimeout = 0
	transport.ExpectContinueTimeout = time.Second

	return transport
}

func (proxy *Proxy) dialDocker(ctx context.Context, _, _ string) (net.Conn, error) {
	dialer := new(net.Dialer)
	dialer.Timeout = dockerDialTimeout

	conn, err := dialer.DialContext(ctx, "unix", proxy.dockerSocket)
	if err != nil {
		return nil, fmt.Errorf("dial private Docker socket: %w", err)
	}

	return conn, nil
}

func (proxy *Proxy) roundTrip(request *http.Request, body []byte) (*http.Response, error) {
	outgoing := request.Clone(request.Context())
	outgoing.RequestURI = ""
	outgoing.URL.Scheme = dockerURLScheme
	outgoing.URL.Host = dockerURLHost
	outgoing.Host = request.Host
	outgoing.Header = request.Header.Clone()
	removeHopHeaders(outgoing.Header)

	if body != nil {
		outgoing.Body = io.NopCloser(bytes.NewReader(body))
		outgoing.ContentLength = int64(len(body))
		outgoing.TransferEncoding = nil
		outgoing.Header.Del("Transfer-Encoding")
		outgoing.Header.Set("Content-Length", fmt.Sprintf("%d", len(body)))
	}

	response, err := proxy.transport.RoundTrip(outgoing)
	if err != nil {
		return nil, fmt.Errorf("call Docker Engine: %w", err)
	}

	return response, nil
}

func (proxy *Proxy) reverseProxyError(writer http.ResponseWriter, request *http.Request, err error) {
	proxy.logger.ErrorContext(
		request.Context(),
		"proxy Docker request",
		logKeyMethod,
		request.Method,
		logKeyPath,
		request.URL.Path,
		logKeyError,
		err,
	)
	writeDockerError(writer, http.StatusBadGateway, "Docker Engine proxy: "+err.Error())
}

func (proxy *Proxy) abortAdmission(parent context.Context, requestID string) {
	ctx, cancel := detachedTimeout(parent)
	defer cancel()

	if err := proxy.hostClient.Abort(ctx, guestapi.PortsAbortRequest{RequestID: requestID}); err != nil {
		proxy.logger.ErrorContext(ctx, "abort published-port admission", logKeyError, err)
	}
}

func (proxy *Proxy) abortTrust(parent context.Context, token string) {
	ctx, cancel := detachedTimeout(parent)
	defer cancel()

	if err := proxy.trust.Abort(ctx, token); err != nil {
		proxy.logger.ErrorContext(ctx, "abort container trust preparation", logKeyError, err)
	}
}

func (proxy *Proxy) prepareTrust(ctx context.Context, body []byte) ([]byte, string, error) {
	if proxy.trust == nil {
		return body, "", nil
	}

	prepared, err := proxy.trust.Prepare(ctx, body)
	if err != nil {
		return nil, "", fmt.Errorf("prepare public container trust: %w", err)
	}

	return prepared.Body, prepared.Token, nil
}

func (proxy *Proxy) commitTrust(parent context.Context, token, containerID string) error {
	if token == "" {
		return nil
	}

	ctx, cancel := detachedTimeout(parent)
	defer cancel()

	if err := proxy.trust.Commit(ctx, token, containerID); err != nil {
		return fmt.Errorf("commit prepared trust bundle: %w", err)
	}

	return nil
}

func (proxy *Proxy) admitCreatePorts(
	ctx context.Context,
	ports []guestapi.PortRequest,
) (string, []guestapi.AdmittedPort, bool, error) {
	if len(ports) == 0 {
		return "", nil, false, nil
	}

	requestID, err := newRequestID()
	if err != nil {
		return "", nil, false, err
	}

	response, err := proxy.hostClient.Admit(ctx, guestapi.PortsAdmitRequest{
		RequestID: requestID,
		Ports:     ports,
	})
	if err != nil {
		return "", nil, false, fmt.Errorf("admit published ports: %w", err)
	}

	return requestID, response.Ports, true, nil
}

func detachedTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
}

func detachRequestCancellation(request *http.Request) (*http.Request, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(request.Context()))

	stopServerCancel := func() bool { return true }
	if serverCtx, ok := request.Context().Value(serverContextKey{}).(context.Context); ok {
		stopServerCancel = context.AfterFunc(serverCtx, cancel)
	}

	return request.WithContext(ctx), func() {
		stopServerCancel()
		cancel()
	}
}

func isStreamRequest(request *http.Request) bool {
	path := strings.TrimSuffix(request.URL.Path, "/")

	if strings.HasSuffix(path, "/events") {
		return true
	}

	if !strings.Contains(path, "/containers/") {
		return false
	}

	return strings.HasSuffix(path, "/logs") ||
		strings.HasSuffix(path, "/stats")
}

func newRequestID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create port admission request ID: %w", err)
	}

	return hex.EncodeToString(random[:]), nil
}

func addCreateWarnings(body []byte, warnings []string) (string, []byte, error) {
	response, err := decodeObject(body, "ContainerCreate response")
	if err != nil {
		return "", nil, err
	}

	containerID, err := optionalString(response, "Id")
	if err != nil {
		return "", nil, fmt.Errorf("ContainerCreate response Id: %w", err)
	}

	if containerID == "" {
		return "", nil, errors.New("ContainerCreate response has no container ID")
	}

	var existing []string

	if raw, ok := response["Warnings"]; ok && !isNull(raw) {
		if err := json.Unmarshal(raw, &existing); err != nil {
			return "", nil, fmt.Errorf("ContainerCreate response Warnings must be strings: %w", err)
		}
	}

	for _, warning := range warnings {
		existing = appendUnique(existing, warning)
	}

	if len(existing) > 0 {
		response["Warnings"] = mustMarshal(existing)
	}

	encoded, err := json.Marshal(response)
	if err != nil {
		return "", nil, fmt.Errorf("marshal ContainerCreate response: %w", err)
	}

	return containerID, encoded, nil
}

func writeAdmissionError(writer http.ResponseWriter, err error) {
	if remote, ok := errors.AsType[*hostclient.RemoteError](err); ok {
		switch remote.Code {
		case "conflict":
			writeDockerError(writer, http.StatusConflict, remote.Message)

			return
		case "policy_denied":
			writeDockerError(writer, http.StatusForbidden, remote.Message)

			return
		}
	}

	writeDockerError(writer, http.StatusBadGateway, "admit published ports: "+err.Error())
}

func writeTrustPrepareError(writer http.ResponseWriter, err error) {
	if _, ok := errors.AsType[*dockerCallError](err); ok {
		writeDockerCallError(writer, err)

		return
	}

	if strings.Contains(err.Error(), "ContainerCreate") {
		writeDockerError(writer, http.StatusBadRequest, err.Error())

		return
	}

	writeDockerError(writer, http.StatusBadGateway, "prepare container trust: "+err.Error())
}

type dockerErrorBody struct {
	Message string `json:"message"`
}

func writeDockerError(writer http.ResponseWriter, status int, message string) {
	body, err := json.Marshal(dockerErrorBody{Message: message})
	if err != nil {
		http.Error(writer, http.StatusText(status), status)

		return
	}

	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	writer.WriteHeader(status)
	_, _ = writer.Write(body)
}

func removeHopHeaders(header http.Header) {
	for token := range strings.SplitSeq(header.Get("Connection"), ",") {
		header.Del(strings.TrimSpace(token))
	}

	for _, name := range []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		header.Del(name)
	}
}
