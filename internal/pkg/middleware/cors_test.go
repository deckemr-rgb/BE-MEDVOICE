package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

type fakeSource struct{ list []string }

func (f *fakeSource) KnownOrigins(context.Context) ([]string, error) { return f.list, nil }

func corsApp(o *Origins) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS(o, time.Minute))
	r.GET("/x", func(c *gin.Context) { c.Status(200) })
	return r
}

func TestPreflightOnlyForKnownOrigins(t *testing.T) {
	src := &fakeSource{list: []string{"http://rs-a.example"}}
	o := NewOrigins(CORSConfig{Static: []string{"http://dev.example"}, Source: src})
	r := corsApp(o)

	pre := func(origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodOptions, "/x", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	assert.Equal(t, 204, pre("http://rs-a.example").Code)
	assert.Equal(t, 204, pre("http://dev.example").Code)
	assert.Equal(t, 403, pre("http://lain.example").Code)

	// Admin RS menambah origin: cache dibuang, origin baru langsung berlaku.
	src.list = append(src.list, "http://rs-b.example")
	assert.Equal(t, 403, pre("http://rs-b.example").Code, "masih di cache")
	o.Invalidate()
	rec := pre("http://rs-b.example")
	assert.Equal(t, 204, rec.Code)
	assert.Equal(t, "http://rs-b.example", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "X-API-Key")
}

func TestNonBrowserRequestPassesThrough(t *testing.T) {
	r := corsApp(NewOrigins(CORSConfig{}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, 200, rec.Code)
	assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
}
