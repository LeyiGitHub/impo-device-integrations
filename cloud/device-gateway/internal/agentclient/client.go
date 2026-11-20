package agentclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

const WorkloadMetadataKey = "x-yxcj-workload-id"

type Config struct {
	Address        string
	ManagementURL  string
	WorkloadID     string
	Contract       string
	RequestTimeout time.Duration
	TLSCAFile      string
	TLSCertFile    string
	TLSKeyFile     string
	TLSServerName  string
}

type Scope struct {
	DeviceID  string
	SessionID string
	TraceID   string
	Locale    string
}

func (s Scope) Validate() error {
	if strings.TrimSpace(s.DeviceID) == "" || strings.TrimSpace(s.SessionID) == "" {
		return errors.New("agent scope requires trusted device_id and session_id")
	}
	return nil
}

type Client struct {
	config     Config
	conn       *grpc.ClientConn
	data       agentv1.AgentRuntimeDataPlaneClient
	control    agentv1.ConversationControlClient
	history    agentv1.ConversationHistoryServiceClient
	httpClient *http.Client
}

func New(config Config) (*Client, error) {
	if strings.TrimSpace(config.Address) == "" || strings.TrimSpace(config.WorkloadID) == "" ||
		strings.TrimSpace(config.Contract) == "" || config.RequestTimeout <= 0 {
		return nil, errors.New("agent client address, workload, contract and timeout are required")
	}
	transportCredentials, err := clientCredentials(config)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(config.Address,
		grpc.WithTransportCredentials(transportCredentials),
		grpc.WithUnaryInterceptor(workloadUnaryInterceptor(config.WorkloadID)),
		grpc.WithStreamInterceptor(workloadStreamInterceptor(config.WorkloadID)),
	)
	if err != nil {
		return nil, fmt.Errorf("create Agent gRPC client: %w", err)
	}
	return &Client{
		config: config, conn: conn,
		data:       agentv1.NewAgentRuntimeDataPlaneClient(conn),
		control:    agentv1.NewConversationControlClient(conn),
		history:    agentv1.NewConversationHistoryServiceClient(conn),
		httpClient: &http.Client{Timeout: config.RequestTimeout},
	}, nil
}

func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *Client) GetRun(ctx context.Context, scope Scope, runID, idempotencyKey string) (*agentv1.GetRunResponse, error) {
	if c == nil || c.control == nil || strings.TrimSpace(runID) == "" {
		return nil, errors.New("agent run lookup is incomplete")
	}
	callContext, requestContext, cancel, err := c.unaryRequest(ctx, scope, "get-run", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return c.control.GetRun(callContext, &agentv1.GetRunRequest{Context: requestContext, RunId: runID})
}

func (c *Client) unaryRequest(ctx context.Context, scope Scope, operation, idempotencyKey string) (context.Context, *agentv1.RequestContext, context.CancelFunc, error) {
	return c.unaryRequestWithin(ctx, scope, operation, idempotencyKey, 0)
}

func (c *Client) unaryRequestWithin(
	ctx context.Context,
	scope Scope,
	operation string,
	idempotencyKey string,
	timeout time.Duration,
) (context.Context, *agentv1.RequestContext, context.CancelFunc, error) {
	if c == nil {
		return nil, nil, nil, errors.New("agent client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = c.config.RequestTimeout
	}
	requestID := fmt.Sprintf("gateway-%s-%d", operation, requestSequence.Add(1))
	requestContext, err := c.RequestContext(scope, requestID, idempotencyKey)
	if err != nil {
		return nil, nil, nil, err
	}
	callContext, cancel := context.WithTimeout(ctx, timeout)
	if deadline, ok := callContext.Deadline(); ok {
		requestContext.DeadlineUnixMs = deadline.UnixMilli()
	}
	return callContext, requestContext, cancel, nil
}

// RequestContext constructs the Agent-owned wire context from a Gateway
// authenticated scope. Callers must never fill Scope from a device payload.
func (c *Client) RequestContext(scope Scope, requestID, idempotencyKey string) (*agentv1.RequestContext, error) {
	if c == nil {
		return nil, errors.New("agent client is nil")
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	requestID = strings.TrimSpace(requestID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if requestID == "" || idempotencyKey == "" {
		return nil, errors.New("agent request_id and idempotency_key are required")
	}
	return &agentv1.RequestContext{
		RequestId: requestID, TraceId: strings.TrimSpace(scope.TraceID),
		DeviceId: scope.DeviceID, SessionId: scope.SessionID,
		IdempotencyKey: idempotencyKey, DeadlineUnixMs: time.Now().Add(c.config.RequestTimeout).UnixMilli(),
		ContractVersion: c.config.Contract, Locale: strings.TrimSpace(scope.Locale),
		Caller: &agentv1.CallerIdentity{
			PrincipalId: c.config.WorkloadID, PrincipalType: "WORKLOAD", WorkloadId: c.config.WorkloadID,
		},
	}, nil
}

// Ready follows Agent Service's own readiness contract rather than treating a
// TCP connection as proof that its required dependencies are available.
func (c *Client) Ready(ctx context.Context) error {
	if c == nil {
		return errors.New("agent client is disabled")
	}
	base := strings.TrimRight(strings.TrimSpace(c.config.ManagementURL), "/")
	if base == "" {
		return errors.New("agent management URL is not configured")
	}
	parsed, err := url.Parse(base + "/readyz")
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errors.New("agent management URL is invalid")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return fmt.Errorf("create Agent readiness request: %w", err)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("Agent readiness unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Agent readiness returned HTTP %d", response.StatusCode)
	}
	return nil
}

func clientCredentials(config Config) (credentials.TransportCredentials, error) {
	values := []string{config.TLSCAFile, config.TLSCertFile, config.TLSKeyFile}
	configured := 0
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			configured++
		}
	}
	if configured == 0 {
		return insecure.NewCredentials(), nil
	}
	if configured != len(values) {
		return nil, errors.New("Agent mTLS requires CA, certificate and private key files")
	}
	caPEM, err := os.ReadFile(config.TLSCAFile)
	if err != nil {
		return nil, fmt.Errorf("read Agent CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("Agent CA file contains no certificates")
	}
	certificate, err := tls.LoadX509KeyPair(config.TLSCertFile, config.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load Agent client certificate: %w", err)
	}
	return credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots,
		Certificates: []tls.Certificate{certificate}, ServerName: strings.TrimSpace(config.TLSServerName),
	}), nil
}

func workloadUnaryInterceptor(workloadID string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, request, response any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, options ...grpc.CallOption) error {
		return invoke(withWorkload(ctx, workloadID), method, request, response, conn, options...)
	}
}

func workloadStreamInterceptor(workloadID string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, descriptor *grpc.StreamDesc, conn *grpc.ClientConn, method string, streamer grpc.Streamer, options ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(withWorkload(ctx, workloadID), descriptor, conn, method, options...)
	}
}

func withWorkload(ctx context.Context, workloadID string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, WorkloadMetadataKey, workloadID)
}
