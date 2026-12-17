// Package portal serves appd's signed-in web portal: a persistent shell with
// Overview, Servers, Team and Settings, rendered on the server from the
// caller's role in the current tenant. With WithHostingRequests it also serves
// the hosting-access request form and the platform admins' Requests page.
//
// Pages are html/template output that works without JavaScript. htmx, vendored
// under static/, upgrades forms and refresh links to partial updates; an htmx
// request goes through the same session, tenant and role checks as a page
// request, and a fragment never contains a control the role cannot use. The
// browser is never an authorization boundary: every write re-checks the role
// against the database.
package portal

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/ui"
)

// Service is what the portal needs from appd's sign-in service: the page
// guard, platform-admin status, and the one hosting-decision path the API also
// uses. *auth.Service implements it.
type Service interface {
	RequirePage(next http.Handler) http.Handler
	IsPlatformAdmin(ctx context.Context, user store.User) bool
	AnyPlatformAdmin(ctx context.Context) (bool, error)
	DecideHostingRequest(ctx context.Context, user store.User, id int64, state string) (store.HostingRequest, error)
	// LookupPair and ClaimPair are the pairing-code claim the API also uses.
	// They authorize the caller, count the attempt and answer a bad code
	// generically, so the portal adds none of that itself.
	LookupPair(ctx context.Context, user store.User, tenantID int64, code string) (agents.PendingPair, error)
	ClaimPair(ctx context.Context, user store.User, tenantID int64, code, name string) (string, error)
}

// Store is the persistence the portal needs; *store.Store implements it.
type Store interface {
	tenant.Store
	ListTenantHostingRequests(ctx context.Context, tenantID int64) ([]store.HostingRequest, error)
	CreateHostingRequest(ctx context.Context, tenantID, requestedBy int64, purpose, region string) (store.HostingRequest, error)
	ListHostingRequestViews(ctx context.Context, state string) ([]store.HostingRequestView, error)
	HostingRequestViewByID(ctx context.Context, id int64) (store.HostingRequestView, error)
	AgentsForTenant(ctx context.Context, tenantID int64) ([]store.Agent, error)
	AgentByID(ctx context.Context, id string) (store.Agent, error)
	ConsumeBootstrapToken(ctx context.Context, tokenHash []byte, userID int64, now time.Time) error
	RecordConfigVersion(ctx context.Context, v store.ConfigVersion) (store.ConfigVersion, error)
	ListConfigVersions(ctx context.Context, tenantID int64, agentID string) ([]store.ConfigVersion, error)
	ConfigVersionByID(ctx context.Context, tenantID int64, agentID string, id int64) (store.ConfigVersion, error)
	SetConfigPreset(ctx context.Context, tenantID int64, agentID string, id int64, name string) error
	ClearConfigPreset(ctx context.Context, tenantID int64, agentID string, id int64) error
	RecordLiveAction(ctx context.Context, a store.LiveAction) (store.LiveAction, error)
	RecentLiveActions(ctx context.Context, tenantID int64, agentID string, limit int) ([]store.LiveAction, error)
}

// ServerChannel is the live agent state the Servers page reads and the
// commands it sends. It is deliberately narrow so a test can fake it;
// *agents.Service implements it.
type ServerChannel interface {
	// View reports a server's last observed state, or agents.Unknown when it
	// is not reporting.
	View(id string) agents.View
	// Connected reports whether the server holds a live channel right now.
	Connected(id string) bool
	// Send runs an action on the server's hostd and waits for its answer.
	Send(ctx context.Context, id, action string) (agents.Result, error)
	// Inventory returns the last complete car and track list the server
	// reported, and false if it never has.
	Inventory(id string) (agents.Inventory, bool)
	// Join returns the join info the server reported while it is Running, and
	// false when it has none. It carries the server password: render it only
	// for workspace members and never log it.
	Join(id string) (agents.JoinInfo, bool)
	// Players returns the player count the server reported while it is
	// Running, and false when it is unknown.
	Players(id string) (agents.Players, bool)
	// Roster returns the players the server listed while it is Running, names
	// cleaned and cut, and false when the list is unknown or its hostd
	// predates it. Names are untrusted: templates escape them.
	Roster(id string) (agent.Roster, bool)
	// CurrentSession returns the session the server reported it runs while
	// Running (agent.SessionPractice, SessionQualify or SessionRace), and
	// false when it is unknown.
	CurrentSession(id string) (string, bool)
	// RestartCheck decides whether stopping or restarting the server needs a
	// confirmation first; see agents.Service.RestartCheck. Every portal path
	// that ends the game server asks it, so none can skip the question.
	RestartCheck(id string, confirmedPlayers int, confirmed bool) (needConfirm bool, players int, known bool)
	// AI returns what the server reported about AI opponents, and false when
	// it is not connected or has not reported a config.
	AI(id string) (agent.AICapability, bool)
	// Config returns the match config the server last reported, and false when
	// it has none or is not connected. It holds password flags, never passwords.
	Config(id string) (agents.ConfigInfo, bool)
	// ApplyIfVersion sends a match to the server's hostd, which refuses it as
	// stale when its config files no longer have the base version, and refuses
	// it when it would restart a running server and allowRestart is false.
	ApplyIfVersion(ctx context.Context, id string, match servercfg.Match, base string, allowRestart bool) (agents.Result, error)
	// CopyAI asks the server's hostd to copy one layout's AI line from the
	// game install into the server folder.
	CopyAI(ctx context.Context, id, track, layout string) (agents.Result, error)
	// RaceControl asks the server's hostd to restart its running server into
	// the race (agent.ActionRaceNow) or back to practice (agent.ActionPractice).
	// It restarts the server: ask RestartCheck first.
	RaceControl(ctx context.Context, id, action string) (agents.Result, error)
	// LiveCommand runs a live admin command (time, weather, broadcast, kick or
	// ban) on the server's running game server; the result carries the
	// server's reply. It refuses with agents.ErrLiveOff when hostd does not
	// offer it, and a kick or ban with agents.ErrPlayerChanged when the last
	// player list does not have that player in that slot.
	LiveCommand(ctx context.Context, id string, cmd agent.LiveCommand) (agents.Result, error)
}

//go:embed templates static
var assets embed.FS

// contentSecurityPolicy lets a page load only appd's own files. There is no
// inline script or style and no eval, so htmx runs with allowEval off.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// Portal serves the portal routes.
type Portal struct {
	service          Service
	store            Store
	tenants          *tenant.Service
	servers          ServerChannel
	log              *slog.Logger
	static           http.Handler
	publicURL        string
	bootstrapLimiter *userLimiter
	hostingRequests  bool
	// localAccounts is set only when appd runs with -local-accounts. It then
	// owns the anonymous first-account page; localAttempts limits it per address.
	localAccounts LocalAccounts
	localAttempts *attemptLimiter
}

// Option configures the optional parts of a Portal.
type Option func(*Portal)

// WithServers wires the live agent channel: the Servers page reads each
// server's observed state and sends Start and Stop through it. Without it,
// every server reads as Unknown and disconnected and commands are refused.
func WithServers(ch ServerChannel) Option {
	return func(p *Portal) { p.servers = ch }
}

// WithHostingRequests turns on the hosting-access request step: the request
// form on the Overview, and the platform admins' Requests page with its
// navigation link. It is off by default until provisioning exists (issue #47,
// issue #49); without it those routes are not registered and answer 404.
func WithHostingRequests() Option {
	return func(p *Portal) { p.hostingRequests = true }
}

// New returns a Portal that authenticates with service and reads st. Without a
// known external address, absolute links such as team invitations are relative.
func New(service Service, st Store, log *slog.Logger, opts ...Option) *Portal {
	return NewWithPublicURL(service, st, log, "", opts...)
}

// NewWithPublicURL returns a Portal whose absolute links are built from base,
// appd's external address such as https://appd.example.
func NewWithPublicURL(service Service, st Store, log *slog.Logger, base string, opts ...Option) *Portal {
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err) // the embedded tree is fixed at build time
	}
	p := &Portal{
		service:          service,
		store:            st,
		tenants:          tenant.New(st),
		log:              log,
		static:           noListing(http.StripPrefix("/portal/static/", http.FileServerFS(sub))),
		publicURL:        strings.TrimRight(base, "/"),
		bootstrapLimiter: newUserLimiter(bootstrapAttempts),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// noListing answers 404 for a directory instead of listing it.
func noListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Register mounts the portal on mux. Every response carries the security
// headers, including redirects and errors.
func (p *Portal) Register(mux *http.ServeMux) {
	mux.Handle("GET /{$}", secure(http.RedirectHandler("/portal/", http.StatusSeeOther)))
	mux.Handle("/portal/", secure(http.HandlerFunc(http.NotFound)))
	for _, name := range ui.Sheets {
		mux.Handle("GET /portal/static/"+name, secure(ui.Handler(name)))
	}
	mux.Handle("GET /portal/static/", secure(p.static))
	mux.Handle("GET /portal/{$}", p.page("overview", tenant.Member))
	mux.Handle("GET /portal/servers", p.page("servers", tenant.Member))
	mux.Handle("GET /portal/team", p.teamPage())
	mux.Handle("GET /portal/settings", p.page("settings", tenant.Admin))
	mux.Handle("GET /portal/servers/add", p.protected(p.addServerPage))
	mux.Handle("POST /portal/servers/add", p.protected(p.lookupServer))
	mux.Handle("POST /portal/servers/claim", p.protected(p.claimServer))
	mux.Handle("GET /portal/servers/status", p.protected(p.serversStatus))
	mux.Handle("GET /portal/servers/{serverID}/content", p.protected(p.serverContent))
	mux.Handle("GET /portal/servers/{serverID}/config", p.protected(p.serverConfig))
	mux.Handle("POST /portal/servers/{serverID}/config", p.protected(p.applyServerConfig))
	mux.Handle("POST /portal/servers/{serverID}/config/ai/copy", p.protected(p.copyAI))
	mux.Handle("POST /portal/servers/{serverID}/config/versions/{versionID}/restore", p.protected(p.restoreVersion))
	mux.Handle("POST /portal/servers/{serverID}/config/versions/{versionID}/preset", p.protected(p.savePreset))
	mux.Handle("POST /portal/servers/{serverID}/config/versions/{versionID}/preset/delete", p.protected(p.deletePreset))
	mux.Handle("POST /portal/servers/{serverID}/{action}", p.protected(p.commandServer))
	mux.Handle("GET /portal/servers/{serverID}/live", p.protected(p.liveControlsFragment))
	mux.Handle("POST /portal/servers/{serverID}/live/{command}", p.protected(p.liveCommand))
	mux.Handle("GET /portal/fragments/team", p.protected(p.teamFragment))
	mux.Handle("POST /portal/teams", p.protected(p.createTeam))
	mux.Handle("POST /portal/team/rename", p.protected(p.renameTeam))
	mux.Handle("POST /portal/team/invites", p.protected(p.inviteTeam))
	mux.Handle("POST /portal/team/members/remove", p.protected(p.removeMember))
	mux.Handle("POST /portal/team/members/role", p.protected(p.setMemberRole))
	mux.Handle("POST /portal/team/transfer", p.protected(p.transferTeam))
	mux.Handle("POST /portal/team/delete", p.protected(p.deleteTeam))
	mux.Handle("POST /portal/team/leave", p.protected(p.leaveTeam))
	mux.Handle("GET /portal/invites/accept", p.protected(p.inviteAcceptPage))
	mux.Handle("POST /portal/invites/accept", p.protected(p.acceptInvite))
	if p.hostingRequests {
		mux.Handle("GET /portal/fragments/hosting-access", p.protected(p.hostingFragment))
		mux.Handle("POST /portal/hosting-requests", p.protected(p.requestHosting))
		mux.Handle("GET /portal/admin/requests", p.protected(p.requestsPage))
		mux.Handle("POST /portal/admin/requests/{id}/{decision}", p.protected(p.decideRequest))
	}
	if p.localAccounts != nil {
		p.registerLocalBootstrap(mux)
	} else {
		mux.Handle("GET /portal/bootstrap", p.protected(p.bootstrapPage))
		mux.Handle("POST /portal/bootstrap", p.protected(p.redeemBootstrap))
	}
}

// secure sets the headers every portal response carries. Cache-Control is
// no-store for everything except the embedded static files.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/portal/static/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// request is what a handler knows once the caller is signed in and their
// tenant is resolved. all holds every tenant the caller belongs to, for the
// navigation's workspace switcher. Admin is decided server-side from configuration.
type request struct {
	user   store.User
	tenant tenant.Tenant
	all    []tenant.Tenant
	admin  bool
	// hosting is whether the request step is on (-hosting-requests).
	hosting bool
}

func (p *Portal) protected(h func(http.ResponseWriter, *http.Request, request)) http.Handler {
	return secure(p.service.RequirePage(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := auth.UserFrom(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		t, all, err := p.currentTenant(r, user)
		switch {
		case errors.Is(err, store.ErrNotFound):
			http.NotFound(w, r)
		case err != nil:
			p.log.Warn("resolve portal tenant", "user", user.ID, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		default:
			h(w, r, request{user: user, tenant: t, all: all, admin: p.service.IsPlatformAdmin(r.Context(), user), hosting: p.hostingRequests})
		}
	})))
}

// currentTenant is the tenant named by ?tenant=, which must be one the user
// belongs to, or else their personal tenant. The role comes from the
// database through the tenant service, never from the request. It also
// returns every tenant the user belongs to, for the workspace switcher.
func (p *Portal) currentTenant(r *http.Request, user store.User) (tenant.Tenant, []tenant.Tenant, error) {
	all, err := p.tenants.List(r.Context(), user)
	if err != nil {
		return tenant.Tenant{}, nil, err
	}
	if raw := r.URL.Query().Get("tenant"); raw != "" {
		id, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil || id <= 0 {
			return tenant.Tenant{}, nil, store.ErrNotFound
		}
		t, ferr := findTenant(all, func(t tenant.Tenant) bool { return t.ID == id })
		return t, all, ferr
	}
	if t, perr := findTenant(all, func(t tenant.Tenant) bool { return t.Kind == tenant.Personal }); perr == nil {
		return t, all, nil
	}
	t, err := findTenant(all, func(tenant.Tenant) bool { return true })
	return t, all, err
}

func findTenant(all []tenant.Tenant, match func(tenant.Tenant) bool) (tenant.Tenant, error) {
	for _, t := range all {
		if match(t) {
			return t, nil
		}
	}
	return tenant.Tenant{}, store.ErrNotFound
}

var funcs = template.FuncMap{"id": func(n int64) string { return strconv.FormatInt(n, 10) }}

func parse(page string) *template.Template {
	return template.Must(template.New("layout.html").Funcs(funcs).ParseFS(assets,
		"templates/layout.html", "templates/hosting.html", "templates/"+page+".html"))
}

var (
	pageTemplates = map[string]*template.Template{
		"overview": parse("overview"), "servers": parse("servers"),
		"team": parse("team"), "settings": parse("settings"), "invite": parse("invite"),
		"requests": parse("requests"), "forbidden": parse("forbidden"),
		"bootstrap": parse("bootstrap"), "add-server": parse("add_server"),
		"server-content": parse("server_content"), "server-config": parse("server_config"),
	}
	fragmentTemplate     = template.Must(template.New("hosting.html").Funcs(funcs).ParseFS(assets, "templates/hosting.html"))
	teamFragmentTemplate = template.Must(template.New("team.html").Funcs(funcs).ParseFS(assets, "templates/team.html"))
	serversFragment      = template.Must(template.New("servers.html").Funcs(funcs).ParseFS(assets, "templates/servers.html"))
	// requestsTemplate renders the request table, or one row of it, alone.
	requestsTemplate = template.Must(template.New("requests.html").Funcs(funcs).ParseFS(assets, "templates/requests.html"))
)
