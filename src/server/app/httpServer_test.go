package app

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestFrontendFS() fs.FS {
	return fstest.MapFS{
		".gitkeep":                 {Data: []byte("")},
		"index.html":               {Data: []byte("<!doctype html><html><body>SPA</body></html>")},
		"favicon.svg":              {Data: []byte("<svg></svg>")},
		"assets/index-abc123.js":   {Data: []byte("console.log('app')")},
		"assets/index-abc123.css":  {Data: []byte("body{color:black}")},
		"assets/mdi-font-123.woff2": {Data: []byte("wOF2")},
	}
}

func newTestRouter(t *testing.T, fsys fs.FS, build string) *gin.Engine {
	t.Helper()
	prevBuild := Build
	Build = build
	t.Cleanup(func() { Build = prevBuild })

	gin.SetMode(gin.TestMode)
	return setupRouter(fsys, func(api *gin.RouterGroup) {
		api.GET("/info", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})
	})
}

func TestRouter_EmbeddedFrontend(t *testing.T) {
	router := newTestRouter(t, newTestFrontendFS(), BuildProd)

	t.Run("registered API route responds normally", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, `{"ok":true}`, w.Body.String())
	})

	t.Run("unknown API route returns 404 JSON instead of SPA HTML", func(t *testing.T) {
		for _, target := range []string{"/api", "/api/nonexistent"} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusNotFound, w.Code, target)
			assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
			assert.JSONEq(t, `{"error":"Endpoint not found"}`, w.Body.String())
		}
	})

	t.Run("swagger route returns 404 JSON in production build", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"Endpoint not found"}`, w.Body.String())
	})

	t.Run("non-GET/HEAD requests do not serve SPA fallback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/account", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"Endpoint not found"}`, w.Body.String())
	})

	t.Run("root, index.html, and SPA client routes serve index.html with 200 and no-cache", func(t *testing.T) {
		for _, target := range []string{"/", "/index.html", "/account", "/admin", "/unknown/route"} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.Code, target)
			assert.Equal(t, "no-cache", w.Header().Get("Cache-Control"), target)
			assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
			assert.Contains(t, w.Body.String(), "SPA")
		}
	})

	t.Run("HEAD request to root returns 200 without body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodHead, "/", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Empty(t, w.Body.String())
	})

	t.Run("static assets under /assets/ serve with immutable cache headers and proper MIME types", func(t *testing.T) {
		cases := []struct {
			path     string
			wantType string
			wantBody string
		}{
			{"/assets/index-abc123.js", "javascript", "console.log('app')"},
			{"/assets/index-abc123.css", "text/css", "body{color:black}"},
			{"/assets/mdi-font-123.woff2", "font/woff2", "wOF2"},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code, tc.path)
			assert.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))
			assert.Contains(t, w.Header().Get("Content-Type"), tc.wantType)
			assert.Equal(t, tc.wantBody, w.Body.String())
		}
	})

	t.Run("root static files serve with standard cache headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "public, max-age=3600", w.Header().Get("Cache-Control"))
		assert.Contains(t, w.Header().Get("Content-Type"), "image/svg+xml")
		assert.Equal(t, "<svg></svg>", w.Body.String())
	})

	t.Run("missing asset under /assets/ returns 404 instead of SPA HTML", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/missing-xyz.js", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"Asset not found"}`, w.Body.String())
	})

	t.Run("hidden files such as .gitkeep are blocked", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/.gitkeep", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

func TestRouter_WithoutEmbeddedIndex(t *testing.T) {
	emptyFS := fstest.MapFS{
		".gitkeep": {Data: []byte("")},
	}

	for _, fsys := range []fs.FS{nil, emptyFS} {
		router := newTestRouter(t, fsys, BuildDev)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"Endpoint not found"}`, w.Body.String())
	}
}
