package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

// AgentClient 通过 SSH 隧道调用远端 stream-agent 的受保护 HTTP 接口。
type AgentClient struct {
	pool    *Pool
	timeout time.Duration
}

// NewAgentClient 创建基于 SSH 隧道的 Agent 客户端。
func NewAgentClient(pool *Pool) *AgentClient {
	return &AgentClient{
		pool:    pool,
		timeout: 12 * time.Second,
	}
}

func (c *AgentClient) Health(ctx context.Context, node store.NodeSecrets) (*protocol.HealthResponse, error) {
	var resp protocol.HealthResponse
	if err := c.doJSON(ctx, node, http.MethodGet, "/api/v1/health", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AgentClient) ListTasks(ctx context.Context, node store.NodeSecrets) ([]protocol.TaskStatus, error) {
	var resp struct {
		Tasks []protocol.TaskStatus `json:"tasks"`
	}
	if err := c.doJSON(ctx, node, http.MethodGet, "/api/v1/tasks", nil, &resp); err != nil {
		return nil, err
	}
	if resp.Tasks == nil {
		return []protocol.TaskStatus{}, nil
	}
	return resp.Tasks, nil
}

func (c *AgentClient) StartTask(ctx context.Context, node store.NodeSecrets, spec protocol.TaskSpec) (*protocol.TaskStatus, error) {
	var resp protocol.TaskStatus
	path := "/api/v1/tasks/" + url.PathEscape(spec.TaskID) + "/start"
	if err := c.doJSON(ctx, node, http.MethodPost, path, spec, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AgentClient) StopTask(ctx context.Context, node store.NodeSecrets, taskID string) (*protocol.TaskStatus, error) {
	var resp protocol.TaskStatus
	path := "/api/v1/tasks/" + url.PathEscape(taskID) + "/stop"
	if err := c.doJSON(ctx, node, http.MethodPost, path, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AgentClient) CheckFile(ctx context.Context, node store.NodeSecrets, filePath string) (*protocol.FileCheckResponse, error) {
	var resp protocol.FileCheckResponse
	req := protocol.FileCheckRequest{Path: filePath}
	if err := c.doJSON(ctx, node, http.MethodPost, "/api/v1/files/check", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AgentClient) ProbeDouyin(ctx context.Context, node store.NodeSecrets, req protocol.DouyinProbeRequest) (*protocol.DouyinProbeResponse, error) {
	var resp protocol.DouyinProbeResponse
	if err := c.doJSON(ctx, node, http.MethodPost, "/api/v1/douyin/probe", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AgentClient) doJSON(ctx context.Context, node store.NodeSecrets, method, path string, reqBody any, respOut any) error {
	var bodyBytes []byte
	if reqBody != nil {
		var err error
		bodyBytes, err = json.Marshal(reqBody)
		if err != nil {
			return err
		}
	}

	httpClient := c.pool.NewTunnelHTTPClient(node, c.timeout)
	// 主机名仅作为 HTTP Host 头，真实连接由 Tunnel DialContext 转发至 node.AgentListenAddr。
	targetURL := "http://stream-agent.local" + path

	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+node.AgentToken)
	if len(bodyBytes) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("agent request %s %s failed: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}

	if resp.StatusCode >= 400 {
		var errResp protocol.ErrorResponse
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return fmt.Errorf("agent error (%d): %s", resp.StatusCode, errResp.Error)
		}
		return fmt.Errorf("agent error (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if respOut != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return fmt.Errorf("decode agent response: %w", err)
		}
	}
	return nil
}
