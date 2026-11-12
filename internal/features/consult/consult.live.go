package consult

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"medvoice-server/internal/pkg/middleware"
)

// Pratinjau transkrip langsung lewat WebSocket: browser -> server ini -> ai-backend (/ai/v1/stream) -> STT, dan sebaliknya.
//
// Browser tidak bisa mengirim header Authorization pada WebSocket; token dikirim sebagai pesan PERTAMA
// ({"t":"auth","token":...}) supaya tidak masuk URL/log. Audio dan teks pratinjau tidak disimpan di mana pun.

const (
	liveMaxFrameBytes = 64 * 1024 // ~2 dtk audio 16 kHz/16-bit per pesan
	liveIdleTimeout   = 90 * time.Second
	liveAuthTimeout   = 10 * time.Second
	liveRatePerMin    = 30
)

type LiveHandler struct {
	svc      Service
	ai       AI
	auth     middleware.Authenticator
	origins  *middleware.Origins
	limiter  middleware.RateLimiter
	upgrader websocket.Upgrader
}

// NewLiveHandler: origin diperiksa setelah identitas diketahui (daftar origin per RS), bukan saat upgrade.
func NewLiveHandler(svc Service, ai AI, auth middleware.Authenticator, origins *middleware.Origins, limiter middleware.RateLimiter) *LiveHandler {
	return &LiveHandler{svc: svc, ai: ai, auth: auth, origins: origins, limiter: limiter,
		upgrader: websocket.Upgrader{ReadBufferSize: 16 << 10, WriteBufferSize: 16 << 10, CheckOrigin: func(*http.Request) bool { return true }}}
}

type liveMsg struct {
	T     string `json:"t"`
	Token string `json:"token,omitempty"`
	Ch    *int   `json:"ch,omitempty"`
	ID    *int   `json:"id,omitempty"`
}

// Stream godoc
//
//	@Summary		WebSocket pratinjau transkrip langsung
//	@Description	Pesan pertama: {"t":"auth","token":"<token dokter/widget>"}. Lalu kirim frame biner audio (<=64 KB) dan perintah {"t":"start|end|bye","ch":0,"id":1}; server meneruskan {"t":"partial|final|drop|status|error",...} dari STT. Tutup 4401 bila token/sesi tidak sah, 4503 bila STT tidak tersedia.
//	@Tags			sessions
//	@Param			id	path	string	true	"ID sesi (UUID)"
//	@Router			/api/v1/sessions/{id}/live/ws [get]
func (h *LiveHandler) Stream(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ws, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(1 << 20)

	_ = ws.SetReadDeadline(time.Now().Add(liveAuthTimeout))
	var first liveMsg
	if mt, data, err := ws.ReadMessage(); err != nil || mt != websocket.TextMessage || json.Unmarshal(data, &first) != nil {
		closeWith(ws, 4401)
		return
	}
	ip := c.ClientIP()
	if first.T != "auth" || first.Token == "" || (h.limiter != nil && !h.limiter.Allow("livews:"+ip, liveRatePerMin)) {
		closeWith(ws, 4401)
		return
	}
	ctx := c.Request.Context()
	p, err := h.auth.Authenticate(ctx, middleware.Credentials{BearerToken: first.Token, IP: ip})
	if err != nil || !p.IsUser() || p.MustChangePassword || p.HasRole(middleware.RoleSuperadmin) || (h.origins != nil && !h.origins.AllowedFor(c.GetHeader("Origin"), c.Request.Host, p.AllowedOrigins)) {
		closeWith(ws, 4401)
		return
	}
	if err := h.svc.AuthorizeLive(ctx, p, id); err != nil {
		closeWith(ws, 4401)
		return
	}
	up, err := h.dialLive(ctx)
	if err != nil { // STT mati/belum siap: UI tetap merekam, hanya pratinjau yang hilang
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"t":"error","code":"stt_unavailable"}`))
		closeWith(ws, 4503)
		return
	}
	defer up.Close()
	// ai-backend menjawab {"t":"ready"} setelah konfigurasi STT; diteruskan apa adanya oleh relay di bawah.

	done := make(chan struct{}, 2)
	go func() { // klien -> AI
		defer func() { done <- struct{}{} }()
		for {
			_ = ws.SetReadDeadline(time.Now().Add(liveIdleTimeout))
			mt, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			switch mt {
			case websocket.BinaryMessage:
				if len(data) <= liveMaxFrameBytes {
					if err := up.WriteMessage(websocket.BinaryMessage, data); err != nil {
						return
					}
				}
			case websocket.TextMessage:
				var m liveMsg
				if json.Unmarshal(data, &m) != nil {
					continue
				}
				if m.T == "start" || m.T == "end" || m.T == "bye" { // hanya perintah yang dikenal diteruskan
					fwd, _ := json.Marshal(liveMsg{T: m.T, Ch: m.Ch, ID: m.ID})
					if err := up.WriteMessage(websocket.TextMessage, fwd); err != nil {
						return
					}
					if m.T == "bye" {
						return
					}
				}
				// {"t":"ping"} cukup mereset batas waktu diam
			}
		}
	}()
	go func() { // AI -> klien
		defer func() { done <- struct{}{} }()
		for {
			mt, data, err := up.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := ws.WriteMessage(websocket.TextMessage, data); err != nil {
					return
				}
			}
		}
	}()
	<-done
	closeWith(ws, websocket.CloseNormalClosure)
}

func closeWith(ws *websocket.Conn, code int) {
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
}

// dialLive membuka sambungan ke relay pratinjau ai-backend.
func (h *LiveHandler) dialLive(ctx context.Context) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := d.DialContext(ctx, h.ai.StreamURL(), h.ai.StreamHeader())
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	return conn, err
}
