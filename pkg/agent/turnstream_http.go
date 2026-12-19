package agent

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// turnStreamKeepalive is how often an idle stream emits an SSE comment.
//
// Not cosmetic. A 397B coder decodes at roughly 14 tok/s, so multi-minute gaps
// between turns are normal, and an idle connection can otherwise be dropped by
// a proxy or the client's own timeout. The comment keeps it alive and is
// ignored by every SSE client.
const turnStreamKeepalive = 30 * time.Second

// Handler serves the stream as Server-Sent Events: the replay buffer first,
// then live turns, until the client disconnects.
//
// SSE rather than a WebSocket deliberately. The traffic is one-directional,
// SSE survives proxies without an upgrade dance, and `curl -N` is a first-class
// client, which makes the endpoint useful before any UI exists.
func (s *TurnStream) Handler() http.HandlerFunc {
	return s.HandlerWithAuth("")
}

// HandlerWithAuth serves GET /stream with optional Bearer token enforcement
// (constant-time comparison) and optional ?task=<ns>/<name> filtering.
func (s *TurnStream) HandlerWithAuth(authToken string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if authToken != "" {
			got := extractStreamBearerToken(r)
			if subtle.ConstantTimeCompare([]byte(got), []byte(authToken)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="meitheal-turnstream"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		// Proxies that buffer would defeat the entire point.
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		taskFilter := strings.TrimSpace(r.URL.Query().Get("task"))
		sub, cancel := s.subscribeFiltered(true, taskFilter)
		defer cancel()

		ticker := time.NewTicker(turnStreamKeepalive)
		defer ticker.Stop()

		enc := json.NewEncoder(w)
		for {
			select {
			case <-r.Context().Done():
				return
			case ev, open := <-sub.ch:
				if !open {
					return
				}
				if _, err := w.Write([]byte("data: ")); err != nil {
					return
				}
				// Encode writes a trailing newline; SSE needs a blank line to
				// terminate the frame, hence the second one below.
				if err := enc.Encode(ev); err != nil {
					return
				}
				if _, err := w.Write([]byte("\n")); err != nil {
					return
				}
				flusher.Flush()
			case ev, open := <-sub.progress:
				if !open {
					return
				}
				if _, err := w.Write([]byte("event: progress\ndata: ")); err != nil {
					return
				}
				if err := enc.Encode(ev); err != nil {
					return
				}
				if _, err := w.Write([]byte("\n")); err != nil {
					return
				}
				flusher.Flush()
			case <-ticker.C:
				if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

// TurnStreamServer serves a TurnStream over HTTP as a controller-runtime
// Runnable, so the manager owns its lifecycle and shuts it down with everything
// else. Mirrors how the audit reaper is registered.
type TurnStreamServer struct {
	// Addr is the bind address. Empty or "0" disables the server, matching
	// the convention the metrics flag already uses.
	Addr   string
	Stream *TurnStream
	// AuthToken, when non-empty, requires `Authorization: Bearer <token>` on
	// every GET /stream request. Required whenever Addr binds off loopback.
	AuthToken string
}

// ValidateTurnStreamBind refuses an unauthenticated non-loopback bind so full
// agent transcripts are never exposed on pod or LAN networks without a token.
func ValidateTurnStreamBind(addr, authToken string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" || trimmed == "0" {
		return nil
	}
	host, _, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("invalid turn-stream bind address %q: %w", addr, err)
	}
	if isLoopbackHost(host) {
		return nil
	}
	if strings.TrimSpace(authToken) == "" {
		return fmt.Errorf(
			"turn-stream bind %q is non-loopback and requires --turn-stream-token-file or MEITHEAL_TURN_STREAM_TOKEN",
			addr,
		)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractStreamBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < len("Bearer ") {
		return ""
	}
	if !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

// NeedLeaderElection reports false: this serves the LOCAL agent's own run, so
// every replica must serve its own stream rather than only the leader.
func (srv *TurnStreamServer) NeedLeaderElection() bool { return false }

// Start satisfies manager.Runnable.
func (srv *TurnStreamServer) Start(ctx context.Context) error {
	if srv.Addr == "" || srv.Addr == "0" || srv.Stream == nil {
		<-ctx.Done()
		return nil
	}
	if err := ValidateTurnStreamBind(srv.Addr, srv.AuthToken); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/stream", srv.Stream.HandlerWithAuth(srv.AuthToken))

	h := &http.Server{
		Addr:    srv.Addr,
		Handler: mux,
		// No WriteTimeout: an SSE response is open for the life of the run,
		// and a write deadline would sever it mid-stream.
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := h.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return h.Shutdown(shutdownCtx)
	}
}
