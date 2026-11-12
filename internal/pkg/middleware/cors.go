package middleware

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// OriginSource menyediakan gabungan origin semua RS aktif (tabel client). Dibaca per request dengan cache singkat
// karena admin RS dapat mengubah daftarnya tanpa restart.
type OriginSource interface {
	KnownOrigins(ctx context.Context) ([]string, error)
}

type CORSConfig struct {
	// Static: origin yang berlaku untuk semua RS (dari env), di samping origin per RS dari Source.
	Static []string
	Source OriginSource
	// CacheTTL: lama daftar origin dari Source disimpan; default 60 detik.
	CacheTTL time.Duration
	MaxAge   time.Duration
}

// Origins memutuskan apakah sebuah origin diizinkan. Dipakai CORS maupun Authenticate (pemeriksaan per RS).
type Origins struct {
	static map[string]struct{}
	source OriginSource
	ttl    time.Duration
	now    func() time.Time

	mu      sync.Mutex
	cached  map[string]struct{}
	fetched time.Time
}

func NewOrigins(cfg CORSConfig) *Origins {
	o := &Origins{static: map[string]struct{}{}, source: cfg.Source, ttl: cfg.CacheTTL, now: time.Now}
	if o.ttl <= 0 {
		o.ttl = time.Minute
	}
	for _, s := range cfg.Static {
		o.static[normalizeOrigin(s)] = struct{}{}
	}
	return o
}

// SetSource memasang sumber origin per RS (dipanggil saat perakitan, setelah service tenant ada).
func (o *Origins) SetSource(src OriginSource) {
	o.mu.Lock()
	o.source, o.cached, o.fetched = src, nil, time.Time{}
	o.mu.Unlock()
}

// Invalidate membuang cache agar perubahan origin RS langsung berlaku.
func (o *Origins) Invalidate() {
	o.mu.Lock()
	o.fetched = time.Time{}
	o.mu.Unlock()
}

// List mengembalikan seluruh origin yang dikenal (statis + semua RS), terurut tidak ditentukan.
func (o *Origins) List(ctx context.Context) []string {
	known := o.known(ctx)
	out := make([]string, 0, len(known)+len(o.static))
	for k := range o.static {
		out = append(out, k)
	}
	for k := range known {
		if _, dup := o.static[k]; !dup {
			out = append(out, k)
		}
	}
	return out
}

// Known: origin terdaftar di mana pun (statis atau salah satu RS).
func (o *Origins) Known(ctx context.Context, origin string) bool {
	n := normalizeOrigin(origin)
	if _, ok := o.static[n]; ok {
		return true
	}
	_, ok := o.known(ctx)[n]
	return ok
}

// AllowedFor: origin kosong (bukan browser lintas origin), same-origin dengan host server, statis, atau ada di daftar RS.
func (o *Origins) AllowedFor(origin, host string, clientOrigins []string) bool {
	if origin == "" {
		return true
	}
	if u, err := url.Parse(origin); err == nil && u.Host != "" && strings.EqualFold(u.Host, host) {
		return true
	}
	n := normalizeOrigin(origin)
	if _, ok := o.static[n]; ok {
		return true
	}
	for _, c := range clientOrigins {
		if normalizeOrigin(c) == n {
			return true
		}
	}
	return false
}

func (o *Origins) known(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		ctx = context.Background()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.source == nil {
		return nil
	}
	if o.cached != nil && o.now().Sub(o.fetched) < o.ttl {
		return o.cached
	}
	list, err := o.source.KnownOrigins(ctx)
	if err != nil {
		if o.cached != nil {
			return o.cached // sumber gangguan: pakai daftar lama
		}
		return nil
	}
	m := make(map[string]struct{}, len(list))
	for _, s := range list {
		m[normalizeOrigin(s)] = struct{}{}
	}
	o.cached, o.fetched = m, o.now()
	return m
}

var (
	corsMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsHeaders = "Authorization, Content-Type, X-API-Key, " + HeaderHospital + ", " + HeaderRequestID
	corsExpose  = HeaderRequestID + ", Retry-After"
)

// CORS menjawab preflight dan memasang header untuk origin yang dikenal. Preflight tidak sampai ke handler, sehingga
// tidak terkena Authenticate (browser tidak mengirim kredensial pada preflight). Penegakan origin per RS ada di Authenticate.
func CORS(o *Origins, maxAge time.Duration) gin.HandlerFunc {
	if maxAge <= 0 {
		maxAge = 10 * time.Minute
	}
	maxAgeSecs := strconv.Itoa(int(maxAge.Seconds()))
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			c.Next()
			return
		}
		h := c.Writer.Header()
		h.Add("Vary", "Origin")
		if !o.Known(c.Request.Context(), origin) && !o.AllowedFor(origin, c.Request.Host, nil) {
			if isPreflight(c) {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			c.Next() // tanpa header CORS: browser yang memblokir
			return
		}
		h.Set("Access-Control-Allow-Origin", origin)
		if isPreflight(c) {
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			h.Set("Access-Control-Allow-Methods", corsMethods)
			h.Set("Access-Control-Allow-Headers", corsHeaders)
			h.Set("Access-Control-Max-Age", maxAgeSecs)
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		h.Set("Access-Control-Expose-Headers", corsExpose)
		c.Next()
	}
}

func isPreflight(c *gin.Context) bool {
	return c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != ""
}

func normalizeOrigin(o string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/"))
}
