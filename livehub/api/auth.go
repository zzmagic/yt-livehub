package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"yt-livehub/livehub/store"
)

const (
	adminPasswordSettingKey = "admin_password_hash"
	sessionCookieName       = "yt_livehub_session"
	sessionTTL              = 24 * time.Hour
)

type sessionEntry struct {
	expiresAt time.Time
}

// AuthManager 负责强制管理员口令验证与内存 Session Token 管理。
type AuthManager struct {
	store    *store.Store
	mu       sync.RWMutex
	sessions map[string]sessionEntry
}

// NewAuthManager 初始化鉴权器；若设置了 envPassword 则更新口令，否则首次启动自动生成随机口令返回。
func NewAuthManager(ctx context.Context, st *store.Store, envPassword string) (mgr *AuthManager, generatedPassword string, err error) {
	mgr = &AuthManager{
		store:    st,
		sessions: make(map[string]sessionEntry),
	}

	if pw := strings.TrimSpace(envPassword); pw != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			return nil, "", err
		}
		if err := st.SetSetting(ctx, adminPasswordSettingKey, string(hash)); err != nil {
			return nil, "", err
		}
		return mgr, "", nil
	}

	_, err = st.GetSetting(ctx, adminPasswordSettingKey)
	if errors.Is(err, store.ErrNotFound) {
		raw, genErr := store.GenerateRandomHex(12) // 24 字符高强度随机口令
		if genErr != nil {
			return nil, "", genErr
		}
		hash, hashErr := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
		if hashErr != nil {
			return nil, "", hashErr
		}
		if setErr := st.SetSetting(ctx, adminPasswordSettingKey, string(hash)); setErr != nil {
			return nil, "", setErr
		}
		return mgr, raw, nil
	}
	if err != nil {
		return nil, "", err
	}
	return mgr, "", nil
}

// Login 校验管理员口令并签发 24 小时有效的随机 Session Token。
func (a *AuthManager) Login(ctx context.Context, password string) (string, error) {
	hash, err := a.store.GetSetting(ctx, adminPasswordSettingKey)
	if err != nil {
		return "", errors.New("admin password not initialized")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return "", errors.New("invalid password")
	}

	tok, err := store.GenerateRandomHex(32)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.pruneExpiredLocked()
	a.sessions[tok] = sessionEntry{expiresAt: time.Now().Add(sessionTTL)}
	a.mu.Unlock()
	return tok, nil
}

// Logout 注销指定 Session Token。
func (a *AuthManager) Logout(token string) {
	if token == "" {
		return
	}
	a.mu.Lock()
	delete(a.sessions, token)
	a.mu.Unlock()
}

// Validate 校验请求中的 Bearer Token 或 Cookie Session，并在有效时滚动续期。
func (a *AuthManager) Validate(r *http.Request) (string, bool) {
	tok := extractToken(r)
	if tok == "" {
		return "", false
	}

	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.sessions[tok]
	if !ok || now.After(entry.expiresAt) {
		delete(a.sessions, tok)
		return "", false
	}
	entry.expiresAt = now.Add(sessionTTL)
	a.sessions[tok] = entry
	return tok, true
}

func (a *AuthManager) pruneExpiredLocked() {
	now := time.Now()
	for k, v := range a.sessions {
		if now.After(v.expiresAt) {
			delete(a.sessions, k)
		}
	}
}

func extractToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}
