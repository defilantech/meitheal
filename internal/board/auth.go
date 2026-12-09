/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package board

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// AuthMode controls how meitheal-board authenticates HTTP clients.
type AuthMode string

const (
	// AuthModeToken requires a shared bearer token (or HttpOnly session cookie
	// exchanged from that token). Default mode.
	AuthModeToken AuthMode = "token"
	// AuthModeProxy trusts an upstream authenticating reverse proxy header
	// (e.g. Tailscale / oauth2-proxy / Authentik).
	AuthModeProxy AuthMode = "proxy"
	// AuthModeNone disables authentication and is strictly restricted to
	// loopback bind addresses (127.0.0.1, ::1, localhost).
	AuthModeNone AuthMode = "none"

	sessionCookieName = "meitheal_board_session"
)

type actorContextKey struct{}

// AuthConfig configures authentication, CSRF checks, and bind-address policy.
type AuthConfig struct {
	Mode           AuthMode
	Token          string
	ProxyHeader    string
	AllowedOrigins []string
	ReadOnly       bool
}

// ValidateAuthAndBind enforces ClusterIP security invariants at startup:
//   - AuthModeNone refuses to bind off loopback (127.0.0.1 / ::1 / localhost).
//   - AuthModeToken requires a non-empty token.
//   - AuthModeProxy requires a non-empty ProxyHeader.
func ValidateAuthAndBind(cfg AuthConfig, listenAddr string) error {
	switch cfg.Mode {
	case AuthModeToken:
		if strings.TrimSpace(cfg.Token) == "" {
			return errors.New("auth=token requires MEITHEAL_BOARD_TOKEN or --token-file")
		}
	case AuthModeProxy:
		if strings.TrimSpace(cfg.ProxyHeader) == "" {
			return errors.New("auth=proxy requires --proxy-header")
		}
	case AuthModeNone:
		if !isLoopbackListenAddr(listenAddr) {
			return fmt.Errorf(
				"auth=none is only permitted on loopback addresses (127.0.0.1, ::1, localhost); refusing to bind %q",
				listenAddr,
			)
		}
	default:
		return fmt.Errorf("unsupported auth mode %q (want token, proxy, or none)", cfg.Mode)
	}
	return nil
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ActorFromContext returns the authenticated caller identity attached by authMiddleware.
func ActorFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(actorContextKey{}).(string); ok && v != "" {
		return v
	}
	return "board-operator"
}

func authMiddleware(cfg AuthConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := authenticateRequest(cfg, r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="meitheal-board"`)
			writeJSONError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if isMutatingMethod(r.Method) {
			if err := checkCSRF(cfg, r); err != nil {
				writeJSONError(w, http.StatusForbidden, err.Error())
				return
			}
		}
		ctx := context.WithValue(r.Context(), actorContextKey{}, actor)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func authenticateRequest(cfg AuthConfig, r *http.Request) (string, bool) {
	switch cfg.Mode {
	case AuthModeNone:
		return "local-operator", true
	case AuthModeProxy:
		user := strings.TrimSpace(r.Header.Get(cfg.ProxyHeader))
		if user == "" {
			return "", false
		}
		return user, true
	case AuthModeToken:
		if tok := extractBearerToken(r); tok != "" && constantTimeEqual(tok, cfg.Token) {
			return "board-token", true
		}
		if c, err := r.Cookie(sessionCookieName); err == nil && constantTimeEqual(c.Value, cfg.Token) {
			return "board-session", true
		}
		return "", false
	default:
		return "", false
	}
}

func extractBearerToken(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func constantTimeEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// checkCSRF rejects cross-site browser mutations using Sec-Fetch-Site and Origin.
func checkCSRF(cfg AuthConfig, r *http.Request) error {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		switch strings.ToLower(sfs) {
		case "same-origin", "same-site", "none":
			// allowed
		default:
			return fmt.Errorf("cross-site request blocked (Sec-Fetch-Site=%s)", sfs)
		}
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return errors.New("invalid Origin header")
	}
	if strings.EqualFold(parsed.Host, r.Host) {
		return nil
	}
	for _, allowed := range cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(strings.TrimSpace(allowed), "/"), strings.TrimRight(origin, "/")) {
			return nil
		}
	}
	return fmt.Errorf("origin %q not allowed", origin)
}
