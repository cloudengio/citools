// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cloudeng.io/cmdutil"
	"cloudeng.io/cmdutil/flags"
	"cloudeng.io/cmdutil/keys"
	"cloudeng.io/cmdutil/subcmd"
	"cloudeng.io/logging/ctxlog"
	"cloudeng.io/webapp/webassets"
	"cloudeng.io/webapp/webauth/jwtutil"
	"cloudeng.io/webapp/websec"
	"github.com/cloudengio/citools/runners/macos/orchestrator/githubclient"
	"github.com/cloudengio/citools/runners/macos/orchestrator/githubwebhook"
	"github.com/cloudengio/citools/runners/macos/orchestrator/internal"
	"github.com/cloudengio/citools/runners/macos/orchestrator/internal/ui"
	"github.com/cloudengio/citools/runners/macos/orchestrator/webui"
)

// startWebUI starts the management web UI / JSON API HTTP server if it is
// enabled in the configuration, returning the server so the caller can shut it
// down. It returns nil, nil when the web UI is disabled. The server is started before
// the rest of initialization completes; the backend's handler is wired in later
// (via SetHandler) so pool/workflow data fills in as it becomes available.
func startWebUI(ctx context.Context, cfg Config, backend *webuiBackend, verifyJWT bool, cookieName string) (*http.Server, error) {
	if cfg.WebUI.ListenAddress == "" {
		return nil, fmt.Errorf("web UI listen address is not configured")
	}
	assetOpts := cfg.WebUI.Reload.Options()
	if len(assetOpts) > 0 {
		assetOpts = append(assetOpts, webassets.WithLogger(ctxlog.Logger(ctx)))
		ctxlog.Info(ctx, "web ui asset reloading enabled", "reload_root", cfg.WebUI.Reload.ReloadRoot)
	}
	server := webui.NewServer(backend, webui.WithAssets(webui.FrontendAssets(assetOpts...)))

	var secOpts []websec.Option
	secOpts = append(secOpts, websec.WithLogger(ctxlog.Logger(ctx)))
	host, _, err := net.SplitHostPort(cfg.WebUI.ListenAddress)
	if err == nil && host != "" {
		secOpts = append(secOpts, websec.WithAllowedHosts("127.0.0.1", "localhost", "::1", host))
	}
	if verifyJWT {
		validator, err := getJWTValidator(ctx, cfg)
		if err != nil {
			return nil, err
		}

		secOpts = append(secOpts, websec.WithJWTCookie(cookieName, validator))
	}

	handler := websec.NewLocalHost(server.Handler(), secOpts...)
	tlsCfg, err := newServerTLSConfig(ctx, cfg.WebUI.TLSCerts, cfg.ICloudKeychain, host)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Addr:              cfg.WebUI.ListenAddress,
		Handler:           handler,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		// Derive every request context from the app context so that cancelling
		// it (e.g. on Ctrl-C) also cancels in-flight handlers, including the
		// long-lived /events SSE stream. Without this, Shutdown would block
		// forever waiting for an open SSE connection to become idle.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		ctxlog.Info(ctx, "starting web ui", "address", cfg.WebUI.ListenAddress, "verify_jwt", verifyJWT, "tls", tlsCfg != nil)
		var serveErr error
		if tlsCfg != nil {
			serveErr = srv.ListenAndServeTLS("", "")
		} else {
			serveErr = srv.ListenAndServe()
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			ctxlog.Error(ctx, "web ui server error", "error", serveErr)
		}
	}()
	return srv, nil
}

func getJWTValidator(ctx context.Context, cfg Config) (jwtutil.Validator, error) {
	if cfg.WebUI.JWTVerification == nil {
		return nil, fmt.Errorf("JWT verification requested, but no verification keys are configured")
	}
	verificationKeys, err := resolveKeyInfo(ctx, cfg.WebUI.JWTVerification.VerificationKeys)
	if err != nil {
		return nil, err
	}
	return jwtutil.ValidatorForKeys(ctx, verificationKeys...)
}

// resolveKeyInfo resolves each spec against the key store in ctx: unlike
// jwtutil's own signer-focused helpers, ValidatorForKeys takes the resolved
// keys.Info directly rather than looking specs up itself.
func resolveKeyInfo(ctx context.Context, specs []keys.KeySpec) ([]keys.Info, error) {
	store, ok := keys.KeyStoreFromContext(ctx)
	if !ok || store == nil {
		return nil, fmt.Errorf("%w: no verification keys available", jwtutil.ErrNoKeyStore)
	}
	infos := make([]keys.Info, 0, len(specs))
	for _, spec := range specs {
		info, ok := store.Get(spec.User, spec.ID)
		if !ok {
			return nil, fmt.Errorf("%w: %v", jwtutil.ErrKeyNotFound, spec)
		}
		infos = append(infos, info)
	}
	return infos, nil
}

// shutdownWebUI stops the web UI server, giving in-flight requests a short grace
// period to drain before force-closing any that remain (e.g. a slow SSE client),
// so Ctrl-C always exits promptly.
func shutdownWebUI(srv *http.Server) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
	}
}

type CommonRunFlags struct {
	WaitForUserInput      bool `subcmd:"wait-for-user-input,,'if set VMs will not be released on exit until the user presses Enter, useful for debugging'"`
	DeleteAcquiredOnClose bool `subcmd:"delete-acquired-on-close,false,'if set VMs acquired from pools will be deleted on orchestrator shutdown, useful for debugging'"`
}

type RunCommand struct{}

type RunFlags struct {
	CommonRunFlags
	DeleteOrphanedVMs bool `subcmd:"delete-orphaned-vms,false,delete any orphaned VMs that are found at startup"`
	NoMenuBar         bool `subcmd:"no-menu-bar,false,disable the macOS menu bar status item"`
	VerifyJWT         bool `subcmd:"verify-jwt,false,enable JWT verification for the web UI server"`
	TLSCertFlags
}

// statusRetention returns how long completed workflow records should be kept in
// the web UI status tracker: at least as long as the longer of the two VM
// retention periods, so a finished job stays visible while its VM lingers.
func statusRetention(cfg Config) time.Duration {
	return max(cfg.Global.SuccessfulVMRetentionPeriod, cfg.Global.FailedVMRetentionPeriod)
}

func reconfigureVMPools(cfg Config, deleteAcquiredOnClose bool) Config {
	for name, poolCfg := range cfg.VMPools {
		poolCfg.DeleteAcquiredOnClose = deleteAcquiredOnClose
		cfg.VMPools[name] = poolCfg
	}
	return cfg
}

// poolCapacity gates the webhook listener's connection to the relay on the VM
// pools being able to run a job, see githubwebhook.WithCapacity. Whilst every
// VM is busy there is nothing to be done with a queued job but wait for one,
// so the connection is dropped and the events stay queued at the relay, where
// another orchestrator reading it can take them instead, until a VM is free
// again.
//
// Only the "queued" events actually need a VM; the "in_progress" and
// "completed" ones are bookkeeping, and holding them at the relay delays only
// that. The jobs themselves are unaffected: a VM is driven to completion
// locally, rather than by the webhooks, so a job running on one finishes, and
// frees its VM, whilst the relay is not being read.
type poolCapacity struct {
	handler *githubclient.WorkflowEventHandler
	changed <-chan struct{}
}

func (c poolCapacity) HasCapacity() bool {
	return c.handler.HasCapacity()
}

func (c poolCapacity) Changed() <-chan struct{} {
	return c.changed
}

func (r RunCommand) Run(ctx context.Context, fl any, _ []string) error {
	fv := fl.(*RunFlags)
	return r.runWithUIMode(ctx, fv, ui.ModeAccessory)
}

func (r RunCommand) runWithUIMode(ctx context.Context, fv *RunFlags, mode ui.Mode) error {
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return fmt.Errorf("no config in context")
	}

	repoClients, ok := cmdutil.ContextValue[*githubclient.RepoClients](ctx)
	if !ok {
		return fmt.Errorf("no repo clients in context")
	}

	// Ensure only one orchestrator runs at a time, so re-opening the app or a
	// stray/orphaned process can't stack multiple instances. The lock is held for
	// the lifetime of this run and released automatically when the process exits.
	unlockRun, err := acquireRunLock()
	if err != nil {
		return err
	}
	defer unlockRun()

	if cmdutil.IsExplicitlySet(subcmd.FlagSetFromContext(ctx).FlagSet(), "delete-acquired-on-close") {
		cfg = reconfigureVMPools(cfg, fv.DeleteAcquiredOnClose)
	}

	if cfg.Webhook.RelayURL == "" {
		return fmt.Errorf("no webhook relay URL is configured: set webhook.relay_url in the configuration file %q", ConfigFileFromContext(ctx))
	}

	opts, err := cfg.Webhook.Options()
	if err != nil {
		return err
	}

	var backend *webuiBackend
	if cfg.WebUI.Enabled {
		cfg.WebUI.TLSCerts = mergeTLSCertConfig(cfg.WebUI.TLSCerts, fv.TLSCertFlags)

		// Start the web UI immediately so it is available (serving config and an
		// empty-but-live dashboard) while the slower parts of initialization below
		// proceed; the handler is wired in once ready and the UI fills in.
		backend = newWebUIBackend(cfg, ConfigFileFromContext(ctx))
		cookieName := ""
		if cfg.WebUI.JWTVerification != nil {
			cookieName = cfg.WebUI.JWTVerification.Name
		}
		if cookieName == "" {
			return fmt.Errorf("no JWT cookie name configured")
		}
		srv, err := startWebUI(ctx, cfg, backend, fv.VerifyJWT || cfg.WebUI.JWTVerification != nil, cookieName)
		if err != nil {
			return err
		}
		if srv != nil {
			defer shutdownWebUI(srv)
		}

	}

	if fv.DeleteOrphanedVMs {
		sweepOrphanedVMs(ctx, cfg)
	}

	wh, err := githubclient.NewWorkflowEventHandler(ctx, cfg.Global.TmpDir, statusRetention(cfg), cfg.VMPools, cfg.Repositories, repoClients,
		githubclient.WithCompletionQueue(
			cfg.Global.CompletionQueueSize,
			cfg.Global.SuccessfulVMRetentionPeriod,
			cfg.Global.FailedVMRetentionPeriod))
	if err != nil {
		return err
	}

	defer func() {
		wh.DrainCompletionQueue(context.Background(), fv.WaitForUserInput)
		if err := wh.Close(context.Background()); err != nil {
			ctxlog.Error(ctx, "failed to close workflow event handler", "error", err)
		}
	}()

	// Wire the handler into the already-running web UI; pool and workflow data
	// now becomes available and early SSE clients are notified to refresh.
	if backend != nil {
		backend.SetHandler(ctx, wh)
	}

	// The relay is read only whilst a VM can be had to run a job on, see
	// poolCapacity.
	capacityCh, releaseCapacity := wh.Subscribe(ctx)
	defer releaseCapacity()

	h := githubwebhook.New(cfg.Webhook.RelayURL, wh.HandleWebhooks,
		githubwebhook.WithStreaming(cfg.Webhook.Streaming),
		githubwebhook.WithCapacity(poolCapacity{handler: wh, changed: capacityCh}))

	u := ui.New(mode)
	if fv.NoMenuBar || !u.IsAvailable() {
		err := h.Listen(ctx, opts)
		if isCleanShutdown(err) {
			return nil
		}
		return err
	}

	webURL := ""
	if cfg.WebUI.Enabled && cfg.WebUI.ListenAddress != "" {
		webURL = formatWebURL(cfg.WebUI.ListenAddress, cfg.WebUI.TLSCerts.Enabled())
	}

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	handler := &runUIHandler{
		ctx:     runCtx,
		cancel:  runCancel,
		cfg:     cfg,
		ui:      u,
		webURL:  webURL,
		logPath: globalFlags.File,
	}

	listenErrCh := make(chan error, 1)
	go func() {
		err := h.Listen(runCtx, opts)
		listenErrCh <- err
		u.Stop()
	}()

	_ = u.Start(runCtx, handler, webURL, globalFlags.File)

	runCancel()
	err = <-listenErrCh
	if isCleanShutdown(err) {
		return nil
	}
	return err
}

type runUIHandler struct {
	ctx      context.Context
	cancel   context.CancelFunc
	cfg      Config
	ui       ui.UI
	webURL   string
	logPath  string
	issuerMu sync.Mutex
}

func (h *runUIHandler) OnOpenWebUI() {
	if h.webURL != "" {
		_ = exec.Command("open", h.webURL).Start()
	}
}

func (h *runUIHandler) OnIssueJWT() {
	go func() {
		if h.cfg.JWTIssuer == nil {
			if h.ui != nil {
				h.ui.Notify(dialogTitle, "The JWT issuer is not configured in the orchestrator configuration.")
			}
			return
		}
		if !h.issuerMu.TryLock() {
			if h.ui != nil {
				h.ui.Notify(dialogTitle, "A JWT issuance session is already active.")
			}
			return
		}
		defer h.issuerMu.Unlock()

		issueCtx, issueCancel := context.WithTimeout(h.ctx, 5*time.Minute)
		defer issueCancel()

		flags := &JWTIssuerFlags{
			Address:       "127.0.0.1:0",
			OneShot:       true,
			OpenBrowser:   true,
			IssueRedirect: true,
		}
		if err := runJWTIssuer(issueCtx, h.cfg, flags); err != nil && !errors.Is(err, context.Canceled) {
			ctxlog.Error(h.ctx, "failed to issue JWT", "error", err)
			if h.ui != nil {
				h.ui.Notify(dialogTitle, "Failed to issue JWT:\n\n"+err.Error())
			}
		}
	}()
}

func (h *runUIHandler) OnViewLogs() {
	lp := h.logPath
	if lp == "" {
		lp = defaultServiceLogPath()
	}
	_ = exec.Command("open", lp).Start()
}

func (h *runUIHandler) IsServiceInstalled() bool {
	return serviceAgent().IsInstalled()
}

func (h *runUIHandler) OnInstallService() {
	go func() {
		time.Sleep(300 * time.Millisecond)
		if err := installLoginService(context.Background(), "", "", "", false); err == nil {
			h.cancel()
		}
	}()
}

func (h *runUIHandler) OnRestartService() {
	agent := serviceAgent()
	if agent.IsInstalled() {
		go func() {
			time.Sleep(300 * time.Millisecond)
			_ = runSteps(context.Background(), false, agent.Restart())
		}()
	}
}

func (h *runUIHandler) OnUninstallService() {
	agent := serviceAgent()
	if agent.IsInstalled() {
		go func() {
			time.Sleep(300 * time.Millisecond)
			_ = runSteps(context.Background(), false, agent.Uninstall()...)
			h.cancel()
		}()
	}
}

func (h *runUIHandler) OnQuit() {
	h.cancel()
}

func defaultServiceLogPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Logs", serviceLabel, internal.OrchestratorBinary+".service.out.log")
}

func formatWebURL(listenAddr string, tlsEnabled bool) string {
	scheme := "http://"
	if tlsEnabled {
		scheme = "https://"
	}
	if strings.HasPrefix(listenAddr, ":") {
		return scheme + "127.0.0.1" + listenAddr
	}
	return scheme + listenAddr
}

// isCleanShutdown reports whether err is a clean shutdown for this command,
// ie. a cancellation or interrupt as per cmdutil.IsCleanShutdown. Every error
// must be clean, since githubwebhook.Listen aggregates ctx.Err() with whatever
// its webhook handlers returned and a run that was both interrupted and
// genuinely broken must still report the failure.
func isCleanShutdown(err error) bool {
	return cmdutil.IsCleanShutdown(err, false)
}

type RunJobFlags struct {
	GitHubFlags
	CommonRunFlags
	Labels flags.Commas `subcmd:"labels,,'labels to select the runner to use, may be repeated and may be comma separated'"`
}

func (r RunCommand) RunJob(ctx context.Context, flags any, _ []string) error {
	fv := flags.(*RunJobFlags)
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return fmt.Errorf("no config in context")
	}
	repoClients, ok := cmdutil.ContextValue[*githubclient.RepoClients](ctx)
	if !ok {
		return fmt.Errorf("no repo clients in context")
	}
	if cmdutil.IsExplicitlySet(subcmd.FlagSetFromContext(ctx).FlagSet(), "delete-acquired-on-close") {
		cfg = reconfigureVMPools(cfg, fv.DeleteAcquiredOnClose)
	}

	rc, err := LookupRepositoryConfig(cfg, fv.GitHubFlags)
	if err != nil {
		return err
	}

	wh, err := githubclient.NewWorkflowEventHandler(ctx, cfg.Global.TmpDir, statusRetention(cfg), cfg.VMPools, []githubclient.RepositoryConfig{rc}, repoClients,
		githubclient.WithCompletionQueue(
			cfg.Global.CompletionQueueSize,
			cfg.Global.SuccessfulVMRetentionPeriod,
			cfg.Global.FailedVMRetentionPeriod))
	if err != nil {
		return err
	}
	defer func() {
		if err := wh.Close(context.Background()); err != nil {
			ctxlog.Error(ctx, "failed to close workflow event handler", "error", err)
		}
	}()

	return wh.RunJob(ctx, rc.Service.Owner, rc.Service.Repo, fv.Labels.Values, fv.WaitForUserInput)
}
