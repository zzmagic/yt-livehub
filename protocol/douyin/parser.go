package douyin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	UserAgent             = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	Referer               = "https://live.douyin.com/"
	DefaultQuality        = "ORIGIN"
	defaultSessionURL     = "https://live.douyin.com"
	defaultRoomAPIURL     = "https://live.douyin.com/webcast/room/web/enter/"
	sessionTTL            = 6 * time.Hour
	sessionRejectedStatus = 444
)

// LiveInfo 保存解析出的抖音直播间实时状态与拉流地址。
type LiveInfo struct {
	RoomID     string
	AnchorName string
	RoomTitle  string
	IsLive     bool
	StreamURL  string
	StreamType string // "flv" | "hls" | ""
	Quality    string
}

// ParseError 封装抖音 API 解析失败及风控/鉴权分类。
type ParseError struct {
	Message     string
	HTTPStatus  int
	RateLimited bool
	AuthFailed  bool
}

func (e *ParseError) Error() string { return e.Message }

func newHTTPError(status int) *ParseError {
	rejected := status == sessionRejectedStatus
	msg := fmt.Sprintf("抖音 API 返回错误: HTTP %d", status)
	if rejected {
		msg = "抖音 API 拒绝了当前会话: HTTP 444（建议在抖音设置中配置 Cookie）"
	}
	return &ParseError{
		Message:     msg,
		HTTPStatus:  status,
		RateLimited: status == http.StatusTooManyRequests || status == http.StatusForbidden || rejected,
		AuthFailed:  status == http.StatusUnauthorized || status == http.StatusForbidden || rejected,
	}
}

// IsRateLimited 判断错误是否属于抖音风控限流（403/429/444）。
func IsRateLimited(err error) bool {
	var pe *ParseError
	return errors.As(err, &pe) && pe.RateLimited
}

// NormalizeQuality 规范化清晰度档位。
func NormalizeQuality(q string) string {
	switch strings.ToUpper(strings.TrimSpace(q)) {
	case "ORIGIN", "FULL_HD1", "HD1", "SD2", "SD1":
		return strings.ToUpper(strings.TrimSpace(q))
	default:
		return DefaultQuality
	}
}

// ExtractRoomID 从 live.douyin.com 链接或纯数字输入中提取 web_rid。
func ExtractRoomID(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", &ParseError{Message: "抖音直播间链接不能为空"}
	}
	if strings.Contains(u, "v.douyin.com") {
		return "", &ParseError{Message: "暂不支持短链接，请复制完整的直播间链接（如 https://live.douyin.com/123456）"}
	}
	if strings.Contains(u, "live.douyin.com") {
		_, after, ok := strings.Cut(u, "live.douyin.com")
		if !ok {
			return "", &ParseError{Message: "无法解析抖音直播间链接"}
		}
		after = strings.TrimLeft(after, "/")
		after, _, _ = strings.Cut(after, "?")
		after, _, _ = strings.Cut(after, "#")
		rid, _, _ := strings.Cut(after, "/")
		rid = strings.TrimSpace(rid)
		if rid != "" {
			return rid, nil
		}
	}
	// 兼容直接输入纯数字房间号。
	if isAllDigits(u) && len(u) >= 4 {
		return u, nil
	}
	return "", &ParseError{Message: "无法解析直播间 ID，请输入 https://live.douyin.com/<房间号> 格式的链接"}
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Parser 负责维护抖音 ttwid 会话并解析直播间开播状态与真实拉流地址。
type Parser struct {
	client     *http.Client
	sessionURL string
	roomAPIURL string

	mu        sync.Mutex
	ttwid     string
	createdAt time.Time
}

// NewParser 创建默认抖音解析器。
func NewParser() *Parser {
	return &Parser{
		client: &http.Client{
			Timeout: 15 * time.Second,
		},
		sessionURL: defaultSessionURL,
		roomAPIURL: defaultRoomAPIURL,
	}
}

// Parse 解析指定抖音直播间的开播状态与最佳拉流地址；遇 401/403/444 自动刷新一次 ttwid 重试。
func (p *Parser) Parse(ctx context.Context, roomURL, userCookie, preferredQuality string) (LiveInfo, error) {
	roomID, err := ExtractRoomID(roomURL)
	if err != nil {
		return LiveInfo{}, err
	}
	quality := NormalizeQuality(preferredQuality)

	for attempt := 0; attempt < 2; attempt++ {
		ttwid, err := p.ensureTTWID(ctx)
		if err != nil {
			return LiveInfo{}, err
		}

		info, err := p.requestRoom(ctx, ttwid, userCookie, roomID, quality)
		if err == nil {
			return info, nil
		}

		var pe *ParseError
		if attempt == 0 && errors.As(err, &pe) && pe.AuthFailed {
			p.invalidateSession()
			continue
		}
		return LiveInfo{}, err
	}

	return LiveInfo{}, &ParseError{Message: "抖音登录会话刷新后仍然无效", AuthFailed: true, RateLimited: true}
}

func (p *Parser) ensureTTWID(ctx context.Context) (string, error) {
	p.mu.Lock()
	if p.ttwid != "" && time.Since(p.createdAt) < sessionTTL {
		tok := p.ttwid
		p.mu.Unlock()
		return tok, nil
	}
	p.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.sessionURL, nil)
	if err != nil {
		return "", &ParseError{Message: fmt.Sprintf("构造 ttwid 请求失败: %v", err)}
	}
	req.Header.Set("User-Agent", UserAgent)

	resp, err := p.client.Do(req)
	if err != nil {
		return "", &ParseError{Message: fmt.Sprintf("获取 ttwid 失败: %v", err)}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newHTTPError(resp.StatusCode)
	}

	var ttwid string
	for _, sc := range resp.Header.Values("Set-Cookie") {
		first, _, _ := strings.Cut(sc, ";")
		first = strings.TrimSpace(first)
		if val, ok := strings.CutPrefix(first, "ttwid="); ok && strings.TrimSpace(val) != "" {
			ttwid = strings.TrimSpace(val)
			break
		}
	}
	if ttwid == "" {
		return "", &ParseError{Message: "无法获取 ttwid cookie，抖音可能更新了接口或拦截了当前 IP"}
	}

	p.mu.Lock()
	p.ttwid = ttwid
	p.createdAt = time.Now()
	p.mu.Unlock()
	return ttwid, nil
}

func (p *Parser) invalidateSession() {
	p.mu.Lock()
	p.ttwid = ""
	p.createdAt = time.Time{}
	p.mu.Unlock()
}

func (p *Parser) requestRoom(ctx context.Context, ttwid, userCookie, roomID, quality string) (LiveInfo, error) {
	apiURL := fmt.Sprintf(
		"%s?aid=6383&app_name=douyin_web&live_id=1&device_platform=web&language=zh-CN&enter_from=web_live&cookie_enabled=true&browser_language=zh-CN&browser_platform=Win32&browser_name=Chrome&browser_version=120&web_rid=%s",
		p.roomAPIURL, roomID,
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return LiveInfo{}, &ParseError{Message: fmt.Sprintf("构造房间请求失败: %v", err)}
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Referer", Referer)
	req.Header.Set("Cookie", buildCookieHeader(ttwid, userCookie))

	resp, err := p.client.Do(req)
	if err != nil {
		return LiveInfo{}, &ParseError{Message: fmt.Sprintf("请求抖音 API 失败: %v", err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return LiveInfo{}, newHTTPError(resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return LiveInfo{}, &ParseError{Message: fmt.Sprintf("读取抖音响应失败: %v", err)}
	}
	return parseRoomResponse(body, roomID, quality)
}

func buildCookieHeader(ttwid, userCookie string) string {
	var extras []string
	for _, part := range strings.Split(userCookie, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if name, _, ok := strings.Cut(part, "="); ok && strings.EqualFold(strings.TrimSpace(name), "ttwid") {
			continue
		}
		extras = append(extras, part)
	}
	if len(extras) == 0 {
		return "ttwid=" + ttwid
	}
	return "ttwid=" + ttwid + "; " + strings.Join(extras, "; ")
}

type apiResponse struct {
	Data struct {
		Message string     `json:"message"`
		Data    []roomData `json:"data"`
	} `json:"data"`
}

type roomData struct {
	Status *int64 `json:"status"`
	Title  string `json:"title"`
	Owner  *struct {
		Nickname string `json:"nickname"`
	} `json:"owner"`
	StreamURL *streamURLData `json:"stream_url"`
}

type streamURLData struct {
	FLVPullURL      map[string]string `json:"flv_pull_url"`
	HLSPullURLMap   map[string]string `json:"hls_pull_url_map"`
	LiveCoreSDKData json.RawMessage   `json:"live_core_sdk_data"`
}

func parseRoomResponse(body []byte, roomID, preferredQuality string) (LiveInfo, error) {
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		preview := string(body)
		if len(preview) > 120 {
			preview = preview[:120]
		}
		return LiveInfo{}, &ParseError{Message: fmt.Sprintf("解析抖音响应 JSON 失败: %v (%s)", err, preview)}
	}

	if len(resp.Data.Data) == 0 {
		if strings.EqualFold(strings.TrimSpace(resp.Data.Message), "room has finished") {
			return LiveInfo{
				RoomID:  roomID,
				IsLive:  false,
				Quality: preferredQuality,
			}, nil
		}
		return LiveInfo{}, &ParseError{Message: "抖音返回的房间数据为空，直播间可能不存在或已下播"}
	}

	room := resp.Data.Data[0]
	isLive := room.Status != nil && *room.Status == 2
	anchor := ""
	if room.Owner != nil {
		anchor = strings.TrimSpace(room.Owner.Nickname)
	}

	var streamURL, streamType string
	if isLive && room.StreamURL != nil {
		streamURL, streamType = selectBestStreamURL(room.StreamURL, preferredQuality)
	}

	return LiveInfo{
		RoomID:     roomID,
		AnchorName: anchor,
		RoomTitle:  strings.TrimSpace(room.Title),
		IsLive:     isLive,
		StreamURL:  streamURL,
		StreamType: streamType,
		Quality:    preferredQuality,
	}, nil
}

type qualityTier struct {
	name   string
	sdkKey string
}

var qualityTiers = []qualityTier{
	{"ORIGIN", "origin"},
	{"FULL_HD1", "uhd"},
	{"HD1", "hd"},
	{"SD2", "sd"},
	{"SD1", "ld"},
}

func selectBestStreamURL(su *streamURLData, preferred string) (string, string) {
	pref := NormalizeQuality(preferred)
	prefIdx := 0
	for i, t := range qualityTiers {
		if t.name == pref {
			prefIdx = i
			break
		}
	}

	// 按 douyin-recorder 策略：先尝试目标清晰度及更低档位，再回看最近更高档位。
	order := make([]qualityTier, 0, len(qualityTiers))
	order = append(order, qualityTiers[prefIdx:]...)
	for i := prefIdx - 1; i >= 0; i-- {
		order = append(order, qualityTiers[i])
	}

	sdkData := parseSDKStreamData(su.LiveCoreSDKData)

	for _, tier := range order {
		if main := sdkData[tier.sdkKey]; main != nil {
			if u := strings.TrimSpace(main.FLV); u != "" {
				return u, "flv"
			}
			if u := strings.TrimSpace(main.HLS); u != "" {
				return u, "hls"
			}
		}
		if u := strings.TrimSpace(su.FLVPullURL[tier.name]); u != "" {
			return u, "flv"
		}
		if u := strings.TrimSpace(su.HLSPullURLMap[tier.name]); u != "" {
			return u, "hls"
		}
	}
	return "", ""
}

type sdkMainStream struct {
	FLV string `json:"flv"`
	HLS string `json:"hls"`
}

func parseSDKStreamData(raw json.RawMessage) map[string]*sdkMainStream {
	res := make(map[string]*sdkMainStream)
	if len(raw) == 0 {
		return res
	}
	var outer struct {
		PullData struct {
			StreamData json.RawMessage `json:"stream_data"`
		} `json:"pull_data"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil || len(outer.PullData.StreamData) == 0 {
		return res
	}

	// stream_data 可能是 JSON 字符串或直接是 JSON 对象，两种都兼容。
	sdBytes := outer.PullData.StreamData
	var asStr string
	if err := json.Unmarshal(sdBytes, &asStr); err == nil && asStr != "" {
		sdBytes = []byte(asStr)
	}

	var parsed struct {
		Data map[string]struct {
			Main *sdkMainStream `json:"main"`
		} `json:"data"`
	}
	if err := json.Unmarshal(sdBytes, &parsed); err != nil {
		return res
	}
	for k, v := range parsed.Data {
		if v.Main != nil {
			res[k] = v.Main
		}
	}
	return res
}
