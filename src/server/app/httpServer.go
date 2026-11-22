package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/killi1812/wfrp5e-character_sheet/docs"
	"go.uber.org/zap"

	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

var (
	signalNotificationCh = make(chan os.Signal, 1)
	frontendFS           fs.FS
)

// SetFrontendFS configures the embedded filesystem used to serve the frontend SPA.
func SetFrontendFS(fsys fs.FS) {
	frontendFS = fsys
}

// Start will start the web server of the app
func Start() {
	// relay selected signals to channel
	// - os.Interrupt, ctrl-c
	// - syscall.SIGTERM, program termination
	signal.Notify(signalNotificationCh, os.Interrupt, syscall.SIGTERM)

	// create scheduler
	schedulerWg := sync.WaitGroup{}
	schedulerCtx := context.Background()
	schedulerCtx, schedulerCancel := context.WithCancel(schedulerCtx)
	zap.S().Debugf("Created scheduler context")

	schedulerWg.Add(1)
	go checkInterrupt(schedulerCtx, &schedulerWg, schedulerCancel)
	zap.S().Debugf("Started CheckInterrupt")

	schedulerWg.Add(1)
	go run(schedulerCtx, &schedulerWg)
	zap.S().Debugf("Started HTTP server")

	schedulerWg.Wait()

	zap.S().Debugf("Terminated program")
}

func checkInterrupt(ctx context.Context, wg *sync.WaitGroup, schedulerCancel context.CancelFunc) {
	defer wg.Done()

	for {
		select {

		case <-ctx.Done():
			zap.S().Debugf("Terminated CheckInterrupt")
			return

		case sig := <-signalNotificationCh:
			zap.S().Debugf("Received signal on notification channel, signal = %v", sig)
			schedulerCancel()
		}
	}
}

func run(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()

	// setup gin
	if Build == BuildProd {
		gin.SetMode(gin.ReleaseMode)
	}

	router := setupRouter(frontendFS, func(basePath *gin.RouterGroup) {
		for _, c := range apis {
			c.RegisterEndpoints(basePath)
		}
		// cleanup
		apis = nil
	})

	addr := fmt.Sprintf(":%d", Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      router,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  10 * time.Second,
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			zap.S().Panicf("Failes to start server err = %+v", err)
		}
	}()
	zap.S().Infof("Started HTTP listen, address = http://localhost%v", srv.Addr)

	// wait for context cancellation
	<-ctx.Done()

	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer timeoutCancel()
	err := srv.Shutdown(timeoutCtx)
	if err != nil {
		zap.S().Errorf("Cannot shut down HTTP server, err = %v", err)
	}
	zap.S().Info("HTTP server was shut down")
}

func setupRouter(fsys fs.FS, registerAPIs func(*gin.RouterGroup)) *gin.Engine {
	registerMimeTypes()

	router := gin.Default()

	// setup swagger
	if Build == BuildDev {
		docs.SwaggerInfo.Title = "Mahjong API"
		docs.SwaggerInfo.Description = "This is the API for the Mahjong game."
		docs.SwaggerInfo.Version = Version
		docs.SwaggerInfo.Host = fmt.Sprintf("localhost:%d", Port)
		docs.SwaggerInfo.BasePath = "/api"
		docs.SwaggerInfo.Schemes = []string{"http"}

		// BUG: 500 error when accessing /swagger/index.html/doc.json
		router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
	}

	// setup controllers
	basePath := router.Group("/api")
	if registerAPIs != nil {
		registerAPIs(basePath)
	}

	registerFrontendRoutes(router, fsys)
	return router
}

func registerMimeTypes() {
	// Minimal container images (e.g. Alpine) lack /etc/mime.types; register webfont MIME types explicitly.
	_ = mime.AddExtensionType(".woff", "font/woff")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".ttf", "font/ttf")
	_ = mime.AddExtensionType(".eot", "application/vnd.ms-fontobject")
}

func registerFrontendRoutes(router *gin.Engine, fsys fs.FS) {
	if !hasEmbeddedIndex(fsys) {
		router.NoRoute(func(c *gin.Context) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Endpoint not found"})
		})
		return
	}

	zap.S().Info("Serving embedded frontend assets")
	router.NoRoute(func(c *gin.Context) {
		reqPath := c.Request.URL.Path
		if isReservedEndpoint(reqPath) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Endpoint not found"})
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.JSON(http.StatusNotFound, gin.H{"error": "Endpoint not found"})
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean("/"+reqPath), "/")
		if hasHiddenSegment(cleanPath) {
			c.JSON(http.StatusNotFound, gin.H{"error": "File not found"})
			return
		}

		if cleanPath != "" {
			cacheControl := cacheControlForPath(cleanPath)
			if serveFSFile(c, fsys, cleanPath, cacheControl) {
				return
			}
			if strings.HasPrefix(cleanPath, "assets/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "Asset not found"})
				return
			}
		}

		if !serveFSFile(c, fsys, "index.html", "no-cache") {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Frontend entrypoint missing"})
		}
	})
}

func hasEmbeddedIndex(fsys fs.FS) bool {
	if fsys == nil {
		return false
	}
	info, err := fs.Stat(fsys, "index.html")
	return err == nil && !info.IsDir()
}

func isReservedEndpoint(reqPath string) bool {
	if reqPath == "/api" || strings.HasPrefix(reqPath, "/api/") {
		return true
	}
	if Build != BuildDev && (reqPath == "/swagger" || strings.HasPrefix(reqPath, "/swagger/")) {
		return true
	}
	return false
}

func hasHiddenSegment(cleanPath string) bool {
	if cleanPath == "" {
		return false
	}
	for _, seg := range strings.Split(cleanPath, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func cacheControlForPath(cleanPath string) string {
	if strings.HasPrefix(cleanPath, "assets/") {
		return "public, max-age=31536000, immutable"
	}
	if cleanPath == "index.html" {
		return "no-cache"
	}
	return "public, max-age=3600"
}

func serveFSFile(c *gin.Context, fsys fs.FS, name, cacheControl string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}

	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, readErr := io.ReadAll(f)
		if readErr != nil {
			return false
		}
		rs = bytes.NewReader(data)
	}

	// Reset Gin's pre-populated 404 status inside NoRoute before ServeContent writes 200 OK.
	c.Status(http.StatusOK)
	if cacheControl != "" {
		c.Header("Cache-Control", cacheControl)
	}
	http.ServeContent(c.Writer, c.Request, info.Name(), info.ModTime(), rs)
	return true
}
