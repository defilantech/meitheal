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

// Command meitheal-board runs the Meitheal Command Center web server: an
// informer-backed Kubernetes API + SSE stream + embedded Kanban SPA with zero
// GitHub Secret access and mandatory authentication when bound off loopback.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/dynamic"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/internal/board"
	boardui "github.com/defilantech/meitheal/internal/board/ui"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(meithealv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		listenAddr          string
		namespace           string
		authMode            string
		tokenFile           string
		proxyHeader         string
		allowedOrigins      string
		readOnly            bool
		llmkubeEnabled      bool
		turnStreamTokenFile string
		turnStreamPort      int
	)

	flag.StringVar(&listenAddr, "listen", "127.0.0.1:8090", "HTTP listen address")
	flag.StringVar(&namespace, "namespace", "meitheal-system", "Namespace containing Meitheal CRs")
	flag.StringVar(&authMode, "auth", string(board.AuthModeToken), "Auth mode: token, proxy, or none (loopback only)")
	flag.StringVar(&tokenFile, "token-file", "",
		"Optional path to bearer token file (overrides MEITHEAL_BOARD_TOKEN)")
	flag.StringVar(&proxyHeader, "proxy-header", "X-Forwarded-User", "Trusted identity header when --auth=proxy")
	flag.StringVar(&allowedOrigins, "allowed-origins", "", "Comma-separated extra allowed Origin URLs for CSRF checks")
	flag.BoolVar(&readOnly, "readonly", false, "Reject all mutating API calls")
	flag.BoolVar(&llmkubeEnabled, "llmkube-discovery", true,
		"Query optional read-only inference.llmkube.dev resources for Fleet Strip")
	flag.StringVar(&turnStreamTokenFile, "turn-stream-token-file", "",
		"Optional path to bearer token file for authenticating to agent GET /stream endpoints "+
			"(overrides MEITHEAL_TURN_STREAM_TOKEN)")
	flag.IntVar(&turnStreamPort, "turn-stream-port", 8082,
		"TCP port used when proxying live agent TurnStream endpoints")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("meitheal-board")

	token := strings.TrimSpace(os.Getenv("MEITHEAL_BOARD_TOKEN"))
	if tokenFile != "" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			log.Error(err, "failed to read --token-file", "path", tokenFile)
			os.Exit(1)
		}
		token = strings.TrimSpace(string(b))
	}

	var origins []string
	for _, o := range strings.Split(allowedOrigins, ",") {
		if t := strings.TrimSpace(o); t != "" {
			origins = append(origins, t)
		}
	}

	authCfg := board.AuthConfig{
		Mode:           board.AuthMode(strings.ToLower(strings.TrimSpace(authMode))),
		Token:          token,
		ProxyHeader:    proxyHeader,
		AllowedOrigins: origins,
		ReadOnly:       readOnly,
	}
	if err := board.ValidateAuthAndBind(authCfg, listenAddr); err != nil {
		log.Error(err, "invalid auth or bind configuration")
		os.Exit(1)
	}

	restCfg, err := ctrl.GetConfig()
	if err != nil {
		log.Error(err, "unable to load kubeconfig")
		os.Exit(1)
	}

	cacheOpts := cache.Options{}
	if namespace != "" {
		cacheOpts.DefaultNamespaces = map[string]cache.Config{namespace: {}}
	}
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:                 scheme,
		Cache:                  cacheOpts,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
	if err != nil {
		log.Error(err, "unable to initialize controller-runtime manager")
		os.Exit(1)
	}

	var dynClient dynamic.Interface
	if llmkubeEnabled {
		if dc, derr := dynamic.NewForConfig(restCfg); derr == nil {
			dynClient = dc
		} else {
			log.Error(derr, "unable to initialize optional LLMKube dynamic client; continuing without it")
		}
	}

	broker := board.NewEventBroker(150 * time.Millisecond)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := board.AttachInformers(ctx, mgr.GetCache(), broker); err != nil {
		log.Error(err, "unable to attach Kubernetes informers")
		os.Exit(1)
	}

	turnStreamToken := strings.TrimSpace(os.Getenv("MEITHEAL_TURN_STREAM_TOKEN"))
	if turnStreamTokenFile != "" {
		b, err := os.ReadFile(turnStreamTokenFile)
		if err != nil {
			log.Error(err, "failed to read --turn-stream-token-file", "path", turnStreamTokenFile)
			os.Exit(1)
		}
		turnStreamToken = strings.TrimSpace(string(b))
	}

	srv := &board.Server{
		Store: &board.Store{
			Client:    mgr.GetClient(),
			Namespace: namespace,
			Dynamic:   dynClient,
		},
		DirectReader:    mgr.GetAPIReader(),
		Broker:          broker,
		Auth:            authCfg,
		UIHandler:       boardui.Handler(),
		TurnStreamToken: turnStreamToken,
		TurnStreamPort:  turnStreamPort,
	}

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	mgrErrCh := make(chan error, 1)
	go func() {
		mgrErrCh <- mgr.Start(ctx)
	}()

	if !mgr.GetCache().WaitForCacheSync(ctx) {
		log.Error(errors.New("cache sync interrupted"), "failed to sync Kubernetes informers")
		os.Exit(1)
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Info("starting meitheal-board",
		"listen", listenAddr,
		"namespace", namespace,
		"auth", authCfg.Mode,
		"readonly", authCfg.ReadOnly,
	)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error(err, "HTTP server failed")
		os.Exit(1)
	}
	if err := <-mgrErrCh; err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "manager exited with error: %v\n", err)
		os.Exit(1)
	}
}
