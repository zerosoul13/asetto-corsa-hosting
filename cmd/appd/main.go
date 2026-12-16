// Command appd is the application server for the hosted platform: sign-in,
// tenants, teams, approvals and the agent channel build on it. This file holds
// only the process wiring.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const shutdownTimeout = 15 * time.Second

var version = "dev"

func main() {
	level := new(slog.LevelVar)
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, log, level, os.Args[1:], os.Stdout)
	stop()
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(2)
	case err != nil:
		log.Error("appd stopped", "error", err)
		os.Exit(1)
	}
}

// validateAuth checks the sign-in flags, then loads the platform admin list.
// Local accounts and OIDC are exclusive: exactly one of the two modes is on,
// and each validates its own flag set.
func (c *config) validateAuth() error {
	if c.localAccounts {
		return c.validateLocal()
	}
	if err := c.oidc.validate(); err != nil {
		return err
	}
	if c.hostingRequests && !c.oidc.enabled() {
		return errors.New("-hosting-requests requires -oidc-issuer")
	}
	return c.validatePlatformAdmins()
}

// validatePlatformAdmins loads the platform admin list. Without the flag
// nobody is a platform admin.
func (c *config) validatePlatformAdmins() error {
	if c.platformAdminsFile == "" {
		return nil
	}
	if !c.oidc.enabled() {
		return errors.New("-platform-admins-file requires -oidc-issuer")
	}
	admins, err := parsePlatformAdminsFile(c.platformAdminsFile)
	if err != nil {
		return err
	}
	c.adminIdentities = admins
	return nil
}

type config struct {
	listen             string
	db                 string
	level              slog.Level
	showVersion        bool
	tlsCert            string
	tlsKey             string
	agentInsecure      bool
	trustedProxies     []netip.Prefix
	oidc               oidcSettings
	platformAdminsFile string
	adminIdentities    map[string]struct{}
	hostingRequests    bool
	// localAccounts turns on appd's own username and password sign-in
	// instead of an OIDC provider.
	localAccounts bool
}

func parseConfig(args []string, usage io.Writer) (config, error) {
	var c config
	var level string
	fs := flag.NewFlagSet("appd", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.BoolVar(&c.showVersion, "version", false, "print the appd version")
	fs.StringVar(&c.listen, "listen", "127.0.0.1:8090", "address to serve HTTP on")
	fs.StringVar(&c.db, "db", "", "path of the SQLite database file; its directory must exist (required)")
	fs.StringVar(&c.tlsCert, "tls-cert", "", "PEM certificate chain; with -tls-key, appd serves HTTPS, which the agent channel requires")
	fs.StringVar(&c.tlsKey, "tls-key", "", "PEM private key for -tls-cert")
	fs.BoolVar(&c.agentInsecure, "agent-insecure-http", false, "accept the agent channel over plain HTTP; local development only, because the VM credential would cross the network in clear text")
	fs.Func("trusted-proxy", "CIDR of a TLS-terminating reverse proxy (repeatable, or comma separated); the agent channel then accepts plain HTTP from that peer when it sends X-Forwarded-Proto: https. The proxy must pass Upgrade headers through", c.addTrustedProxies)
	fs.StringVar(&level, "log-level", "info", "log level: debug, info, warn or error")
	fs.StringVar(&c.platformAdminsFile, "platform-admins-file", "", "owner-only file with one issuer|subject platform admin identity per line")
	fs.BoolVar(&c.hostingRequests, "hosting-requests", false, "turn on the hosting-access request step (portal form and Requests page, and the /api/**/hosting-requests API); off until provisioning exists. Requires -oidc-issuer")
	fs.BoolVar(&c.localAccounts, "local-accounts", false, "sign in with built-in username and password accounts instead of an OIDC provider; needs -public-url and excludes -oidc-*")
	c.oidc.register(fs)
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.showVersion {
		return c, nil
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := c.validate(level); err != nil {
		return c, err
	}
	return c, nil
}

// addTrustedProxies parses one -trusted-proxy value: CIDRs, comma separated.
// A /0 is refused because it would trust every peer.
func (c *config) addTrustedProxies(v string) error {
	for part := range strings.SplitSeq(v, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return fmt.Errorf("%q is not a CIDR such as 10.0.0.0/24", part)
		}
		if p.Bits() == 0 {
			return fmt.Errorf("%q would trust every peer", part)
		}
		c.trustedProxies = append(c.trustedProxies, p.Masked())
	}
	return nil
}

func (c *config) validate(level string) error {
	if err := c.level.UnmarshalText([]byte(level)); err != nil || !isPlainLevel(level) {
		return fmt.Errorf("-log-level must be debug, info, warn or error, got %q", level)
	}
	if _, _, err := net.SplitHostPort(c.listen); err != nil {
		return fmt.Errorf("-listen %q: %w", c.listen, err)
	}
	if (c.tlsCert == "") != (c.tlsKey == "") {
		return errors.New("-tls-cert and -tls-key must be set together")
	}
	if c.db == "" {
		return errors.New("-db is required")
	}
	if info, err := os.Stat(filepath.Dir(c.db)); err != nil || !info.IsDir() {
		return fmt.Errorf("-db %q: parent directory must exist", c.db)
	}
	return c.validateAuth()
}

// isPlainLevel rejects the offset forms ("info+2") that slog accepts.
func isPlainLevel(s string) bool {
	switch s {
	case "debug", "info", "warn", "error":
		return true
	}
	return false
}

// run picks the command from args. Flags with no subcommand mean "serve", so
// existing invocations keep working.
func run(ctx context.Context, log *slog.Logger, level *slog.LevelVar, args []string, stdout io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return runServe(ctx, log, level, args, stdout)
	}
	commands := map[string]func([]string) error{
		"serve":   func(a []string) error { return runServe(ctx, log, level, a, stdout) },
		"backup":  func(a []string) error { return runBackup(ctx, log, time.Now, a) },
		"restore": func(a []string) error { return runRestore(ctx, log, a) },
		"agent":   func(a []string) error { return runAgent(ctx, log, time.Now, a, stdout) },
		"admin":   func(a []string) error { return runAdmin(ctx, log, time.Now, a, stdout) },
		"user":    func(a []string) error { return runUser(ctx, log, time.Now, a, stdout, os.Stdin) },
	}
	if cmd, ok := commands[args[0]]; ok {
		return cmd(args[1:])
	}
	return fmt.Errorf("unknown command %q (want serve, backup, restore, agent, admin or user)", args[0])
}

func runServe(ctx context.Context, log *slog.Logger, level *slog.LevelVar, args []string, stdout io.Writer) error {
	cfg, err := parseConfig(args, os.Stderr)
	if err != nil {
		return err
	}
	if cfg.showVersion {
		_, writeErr := fmt.Fprintln(stdout, version)
		return writeErr
	}
	level.Set(cfg.level)

	db, err := openDatabase(ctx, cfg.db)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			log.Warn("close database", "error", cerr)
		}
	}()
	if err = prepareAdmins(ctx, log, db, cfg, stdout); err != nil {
		return err
	}

	agentSvc := agents.New(db, agents.Options{
		AllowInsecure: cfg.agentInsecure, TrustedProxies: cfg.trustedProxies, Log: log,
		OnConfig:  agents.SettleVersions(ctx, log, db),
		PublicURL: cfg.oidc.publicURL, // hostd links here: the only origin sign-in accepts
	})
	log.Info("agent channel transports", "accepts", agentSvc.Transports())
	defer agentSvc.Close() // hijacked connections are not covered by the HTTP server's shutdown

	routes, err := authRoutes(cfg, db, agentSvc, log)
	if err != nil {
		return err
	}
	ln, err := listen(ctx, log, cfg)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           newHandler(db, agentSvc.Handler(), routes...),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return serve(ctx, log, srv, ln)
}

// openDatabase opens the database and applies pending migrations.
func openDatabase(ctx context.Context, path string) (*store.Store, error) {
	db, err := store.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if err = db.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// prepareAdmins warns about the deprecated admins file, explains local-account
// mode, and, while nobody is a platform admin, prints a one-time bootstrap token. With local accounts the
// token is redeemed by creating the first account anonymously, so the message
// says so.
func prepareAdmins(ctx context.Context, log *slog.Logger, db *store.Store, cfg config, stdout io.Writer) error {
	if cfg.platformAdminsFile != "" {
		log.Warn("-platform-admins-file is deprecated and will be removed in a future release; "+
			"use \"appd admin grant -db PATH -user ID\" and the portal's bootstrap page instead",
			"file", cfg.platformAdminsFile)
	}
	if cfg.localAccounts {
		if err := localModeNotice(stdout, cfg); err != nil {
			return err
		}
	}
	return maybePrintBootstrapToken(ctx, log, db, cfg, stdout)
}

// listen opens cfg.listen, wrapped in TLS when -tls-cert is set. Without TLS
// the agent channel accepts only trusted-proxy, tailnet or -agent-insecure-http connections.
func listen(ctx context.Context, log *slog.Logger, cfg config) (net.Listener, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		return nil, err
	}
	if cfg.tlsCert == "" {
		if !cfg.agentInsecure && len(cfg.trustedProxies) == 0 {
			log.Warn("agent channel accepts only tailnet-to-tailnet plain HTTP: appd is not serving TLS; pass -tls-cert and -tls-key, or -trusted-proxy behind a TLS proxy")
		}
		return ln, nil
	}
	cert, err := tls.LoadX509KeyPair(cfg.tlsCert, cfg.tlsKey)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("-tls-cert/-tls-key: %w", err)
	}
	// HTTP/1.1 only: the agent channel upgrades the connection, which HTTP/2 cannot.
	return tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}), nil
}

// serve runs srv until it fails or ctx ends, then drains in-flight requests
// for at most shutdownTimeout.
func serve(ctx context.Context, log *slog.Logger, srv *http.Server, ln net.Listener) error {
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("appd listening", "version", version, "addr", ln.Addr().String())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("appd shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("http shutdown", "error", err)
	}
	return nil
}
