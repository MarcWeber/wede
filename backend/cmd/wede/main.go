package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"wede/backend/internal/appdata"
	"wede/backend/internal/auth"
	"wede/backend/internal/collab"
	"wede/backend/internal/config"
	"wede/backend/internal/folder"
	"wede/backend/internal/logbuf"
	"wede/backend/internal/lsp"
	"wede/backend/internal/presence"
	"wede/backend/internal/rrcontrol"
	"wede/backend/internal/tasks"
	"wede/backend/internal/trust"
	"wede/backend/internal/tunnel"
	"wede/backend/internal/workspace"
)

// Version is injected at build time via -ldflags "-X main.Version=vX.Y.Z".
// Falls back to "dev" when running without ldflags (e.g. go run).
var Version = "dev"

// securityHeaders wraps a handler and injects security headers on every
// response.  Frame-embedding behaviour is controlled by cfg.FrameAncestors:
//
//   - Empty (default): emit X-Frame-Options: DENY and
//     Content-Security-Policy: frame-ancestors 'self'  — blocks all
//     cross-origin embedding (safe standalone default).
//   - Non-empty: emit Content-Security-Policy: frame-ancestors <value>
//     and omit X-Frame-Options so the CSP directive takes sole effect.
//     This allows the Vulos OS shell (or any other trusted origin) to
//     embed wede in an iframe.  Example value: "https://vulos.org".
func securityHeaders(cfg *config.Config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.FrameAncestors != "" {
			// Cross-origin embedding allowed for the listed origins.
			w.Header().Set("Content-Security-Policy", "frame-ancestors "+cfg.FrameAncestors)
		} else {
			// Default: deny all cross-origin framing.
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// When the request arrived over HTTPS (direct TLS or via a reverse proxy
		// that sets X-Forwarded-Proto), tell the browser to always use HTTPS.
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

type configFlags []string

func (c *configFlags) String() string { return strings.Join(*c, " ") }
func (c *configFlags) Set(v string) error {
	*c = append(*c, v)
	return nil
}

func createLoginTokenFile(dir string, out io.Writer) error {
	token, err := auth.CreateOneTimeLoginTokenFile(dir)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Created login token file: .wede_one_time_login_%s\n", token); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "login_token=%s\n", token); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Token passed the password-strength check.")
	return err
}

func main() {
	portFlag := flag.String("port", "", "Override port (default: from config or 9090)")
	pFlag := flag.String("p", "", "Override port (shorthand)")
	versionFlag := flag.Bool("version", false, "Print version and exit")
	createLoginTokenFileFlag := flag.Bool("create-login-token-file", false, "Create a strong one-time login token file and print its token")
	var configs configFlags
	flag.Var(&configs, "configs", "Layered config: keys:cached|hot:source (repeatable)")
	flag.Parse()

	if *versionFlag {
		fmt.Println("wede", Version)
		os.Exit(0)
	}
	if *createLoginTokenFileFlag {
		cwd, err := os.Getwd()
		if err != nil {
			log.Fatal(err)
		}
		if err := createLoginTokenFile(cwd, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}

	configLayers, err := config.ParseLayerSpecs(configs)
	if err != nil {
		log.Fatalf("configs: %v", err)
	}
	cfgStore, err := config.LoadLayers(configLayers)
	if err != nil {
		log.Fatal(err)
	}
	cfg := cfgStore.Current()
	for _, src := range cfgStore.Sources() {
		log.Printf("config layer: %s", src)
	}
	dataDir := cfg.DataDir()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatalf("data directory %s: %v", dataDir, err)
	}
	appdata.SetDir(dataDir)
	log.Printf("data directory: %s", dataDir)

	// Keep the last 1000 log lines for the UI log_view tab (T8). This tees to
	// stderr, so the normal container log is unchanged.
	logBuffer := logbuf.New(os.Stderr, 1000)
	log.SetOutput(logBuffer)

	// Optional user-defined language servers (<data-dir>/lsp.json) — add LSP
	// support for any language without recompiling. Missing file is fine.
	if err := lsp.LoadConfig(filepath.Join(dataDir, "lsp.json")); err != nil {
		log.Printf("lsp config: %v", err)
	}

	if *portFlag != "" {
		cfg.Port = *portFlag
	} else if *pFlag != "" {
		cfg.Port = *pFlag
	}

	var defaultPath string
	args := flag.Args()
	if len(args) > 0 {
		defaultPath = args[0]
	}

	rootFolder := folder.NewWithDataDir(defaultPath, dataDir)
	// Confine runtime folder-open / workspace-create requests to the configured
	// allowed base (default: $HOME). The boot path above is the owner's explicit
	// launch choice and is intentionally exempt from this restriction.
	rootFolder.SetAllowedRoot(cfg.WorkspaceRoot)

	// Workspace registry: the multi-project backbone. The boot workspace is adopted
	// as the default workspace so the solo-user case works with zero setup; additional
	// projects can be opened as further workspaces via /api/workspaces.
	wsMgr := workspace.NewManager(cfg.FrameAncestors, cfg.WorkspaceRoot)
	rrNameCache := filepath.Join(dataDir, "rrcontrol-names")
	rrRecordingsDefault := filepath.Join(dataDir, "recordings")
	if err := wsMgr.SetTabSessionPath(filepath.Join(dataDir, "tab-sessions.json")); err != nil {
		log.Printf("tab session persistence: %v", err)
	}
	if cfg.RRControl.NameCache != "" {
		rrNameCache = cfg.RRControl.NameCache
	}
	rrRecordingsDir := cfg.RRControl.RecordingsDirectory
	if rrRecordingsDir == "" && cfg.RRControl.Record != "" && cfg.RRControl.Record != "off" {
		rrRecordingsDir = rrRecordingsDefault
	}
	if rrRecordingsDir != "" {
		rrRecordingsDir = expandTilde(rrRecordingsDir)
	}

	authHandler := auth.NewWithDataDirAndSessionTTL(cfg.Password, dataDir, cfg.SessionTimeout())
	rrControl, err := rrcontrol.New(rrcontrol.Options{
		ControlMode:              cfg.RRControl.Control,
		Record:                   cfg.RRControl.Record,
		ControlCanvasRecording:   cfg.RRControl.ControlCanvasRecording,
		ControlCanvasTiling:      cfg.RRControl.ControlCanvasTiling,
		ControlCanvasQuality:     cfg.RRControl.ControlCanvasQuality,
		ControlCanvasWebPQuality: cfg.RRControl.ControlCanvasWebPQuality,
		ControlCanvasCheckSecs:   cfg.RRControl.ControlCanvasCheckSecs,
		ControlAllowRecording:    cfg.RRControl.ControlAllowRecording,
		Logging:                  cfg.RRControl.Logging,
		MaskPasswords:            cfg.RRControl.MaskPasswords,
		ControlMaskPasswords:     cfg.RRControl.ControlMaskPasswords,
		RecordMaskPasswords:      cfg.RRControl.RecordMaskPasswords,
		Compress:                 cfg.RRControl.Compress,
		NameCache:                rrNameCache,
		RecordingsDirectory:      rrRecordingsDir,
		AuthTokenKeys:            []string{"wede_token"},
		Authenticate:             authHandler.Middleware,
		IsTeacher: func(r *http.Request) bool {
			return auth.GetRole(r) == auth.RoleOwner || authHandler.IsTeacher(auth.GetUsername(r))
		},
	})
	if err != nil {
		log.Fatalf("rrcontrol config: %v", err)
	}
	tokenLinkDir, cwdErr := os.Getwd()
	if cwdErr != nil {
		log.Printf("token link login: could not determine working directory: %v", cwdErr)
		tokenLinkDir = "."
	}
	wsMgr.SetTeacherChecker(authHandler.IsTeacher)

	applyConfig := func(c *config.Config) {
		if err := rrControl.SetControlMode(c.RRControl.Control); err != nil {
			log.Printf("rrcontrol config reload: %v", err)
		}
		if err := rrControl.SetRecordMode(c.RRControl.Record); err != nil {
			log.Printf("rrcontrol record config reload: %v", err)
		}
		if err := rrControl.SetCanvasRecording(c.RRControl.ControlCanvasRecording); err != nil {
			log.Printf("rrcontrol canvas config reload: %v", err)
		}
		rrControl.SetCanvasCapture(c.RRControl.ControlCanvasTiling, c.RRControl.ControlCanvasQuality, c.RRControl.ControlCanvasWebPQuality, c.RRControl.ControlCanvasCheckSecs)
		rrControl.SetControlAllowRecording(c.RRControl.ControlAllowRecording)
		controlMask := false
		if c.RRControl.ControlMaskPasswords != nil {
			controlMask = *c.RRControl.ControlMaskPasswords
		} else if c.RRControl.MaskPasswords != nil {
			controlMask = *c.RRControl.MaskPasswords
		}
		recordMask := true
		if c.RRControl.RecordMaskPasswords != nil {
			recordMask = *c.RRControl.RecordMaskPasswords
		}
		rrControl.SetControlMaskPasswords(controlMask)
		rrControl.SetRecordMaskPasswords(recordMask)
		recordingsDir := c.RRControl.RecordingsDirectory
		if recordingsDir == "" && c.RRControl.Record != "" && c.RRControl.Record != "off" {
			recordingsDir = rrRecordingsDefault
		}
		if recordingsDir != "" {
			recordingsDir = expandTilde(recordingsDir)
		}
		rrControl.SetRecordingsDirectory(recordingsDir)
		compress := true
		if c.RRControl.Compress != nil {
			compress = *c.RRControl.Compress
		}
		rrControl.SetCompress(compress)
		rrControl.SetLogging(c.RRControl.Logging)
		authHandler.SetCredentials(c.Password, c.Users)
		authHandler.SetSessionTTL(c.SessionTimeout())
		authHandler.SetTokenLinkLogin(c.TokenLinkLogin, tokenLinkDir)
		authHandler.SetTeachers(c.Teachers)
		authHandler.SetDebug(c.Debug)
		wsMgr.SetDefaultTimeout(c.Defaults.Timeout())
		wsMgr.SetVisibleTabTypes(c.VisibleTabTypes)
		wsMgr.SetFileHidePatterns(c.FileHidePatterns)
		wsMgr.SetAllowCustomDirectory(c.WorkspaceAllowCustomDirectory)
		wsMgr.SetTemplates(templatesFrom(c, rootFolder.Current()))
		if err := wsMgr.SetPersistMode(c.PersistMode); err != nil {
			log.Printf("persist_mode config reload: %v", err)
		}
		if err := wsMgr.SetPersistModeDirtySecs(c.PersistModeDirtySecs); err != nil {
			log.Printf("persist_mode_dirty_secs config reload: %v", err)
		}
		collab.SetDebug(c.Debug)
		if c.Debug {
			presence.SetDebugFn(log.Printf)
		} else {
			presence.SetDebugFn(nil)
		}
	}
	applyConfig(cfg)
	cfgStore.StartHotReload(time.Second, applyConfig)

	// Adopt the boot folder as the default workspace so the solo-user case works
	// with zero setup. Without a boot path there is no root to adopt; the UI then
	// asks the user to open a folder or pick a configured template, so the
	// workspace always ends up with a folder attached.
	if rootFolder.HasWorkspace() {
		wsMgr.Register("default", rootFolder)
	}
	wsMgr.StartJanitor(5 * time.Second)

	var tunnelMgr *tunnel.Manager
	if cfg.TunnelEnabled {
		tunnelMgr = tunnel.NewWithDataDir("127.0.0.1:"+cfg.Port, dataDir)
	}

	mux := http.NewServeMux()

	// Public branding for the login/theme screens (no secrets).
	mux.HandleFunc("GET /api/branding", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"branding": cfgStore.Current().Branding})
	})

	// Public UI defaults (media view preferences). Users may override these
	// locally; the config supplies the initial/default choice.
	mux.HandleFunc("GET /api/ui-config", func(w http.ResponseWriter, r *http.Request) {
		c := cfgStore.Current()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"view_image":                       c.ViewImage,
			"view_pdf":                         c.ViewPdf,
			"workspace_allow_custom_directory": c.WorkspaceAllowCustomDirectory,
			"rrcontrol":                        c.RRControl.Control,
			"rrcontrol_record":                 c.RRControl.Record,
		})
	})
	registerRRControlRoutes(mux, rrControl.Handler())

	// Public auth routes
	mux.HandleFunc("POST /api/auth/login", authHandler.Login)
	mux.HandleFunc("GET /api/auth/check", authHandler.Check)
	mux.HandleFunc("POST /api/auth/redeem", authHandler.HandleRedeem) // public: exchange an invite token for a session
	mux.HandleFunc("GET /api/anonymous/sessions", wsMgr.HandleAnonymousTemplates)
	mux.HandleFunc("POST /api/anonymous/sessions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Template string `json:"template"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Template == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "template required"})
			return
		}
		session, role, err := wsMgr.CreateAnonymousSession(body.Template, "")
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "this public workspace cannot be joined"})
			return
		}
		token := authHandler.NewGuestSession(session.ID, role)
		if token == "" {
			http.Error(w, "could not create guest session", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": token, "username": "anon", "role": string(role),
			"session": map[string]string{"id": session.ID, "name": session.Name, "template": session.Template},
		})
	})
	mux.Handle("DELETE /api/auth/logout", authHandler.Middleware(http.HandlerFunc(authHandler.Logout)))
	mux.Handle("POST /api/auth/username", authHandler.Middleware(http.HandlerFunc(authHandler.SetUsername)))

	// Protected API routes
	protected := http.NewServeMux()

	// Owner-only share-token management (Middleware runs first via the /api/ mount,
	// so RequireOwner can read the role from context).
	re := authHandler.RequireEditor // wrap mutating handlers: viewers get 403
	ro := authHandler.RequireOwner
	protected.Handle("POST /api/auth/tokens", ro(http.HandlerFunc(authHandler.HandleMintToken)))
	protected.Handle("GET /api/auth/tokens", ro(http.HandlerFunc(authHandler.HandleListTokens)))
	protected.Handle("DELETE /api/auth/tokens/{id}", ro(http.HandlerFunc(authHandler.HandleRevokeToken)))

	if tunnelMgr != nil {
		protected.Handle("GET /api/tunnel", ro(http.HandlerFunc(tunnelMgr.HandleGet)))
		protected.Handle("PUT /api/tunnel/config", ro(http.HandlerFunc(tunnelMgr.HandleSetConfig)))
		protected.Handle("POST /api/tunnel/start", ro(http.HandlerFunc(tunnelMgr.HandleStart)))
		protected.Handle("POST /api/tunnel/stop", ro(http.HandlerFunc(tunnelMgr.HandleStop)))
	}

	// Server log tail for the UI log_view tab (T8). Returns the last n lines.
	protected.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		n := 200
		if v := r.URL.Query().Get("n"); v != "" {
			if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 && parsed <= 1000 {
				n = parsed
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"lines": logBuffer.Snapshot(n)})
	})

	protected.HandleFunc("GET /api/folder", rootFolder.HandleGet)
	// Opening a folder adopts a new workspace root and grants a shell/edit surface
	// over it, so it is gated to editor+ (viewers are rejected) and the target path
	// is restricted to the allowed base inside the handler.
	protected.Handle("POST /api/folder/open", re(http.HandlerFunc(rootFolder.HandleOpen)))
	protected.HandleFunc("GET /api/folder/browse", rootFolder.HandleBrowse)

	// Workspace registry endpoints (multi-project backbone). Per-workspace scoping of the
	// file/git/etc. routes under /api/workspaces/{id}/... is layered on in later slices.
	protected.HandleFunc("GET /api/workspaces", wsMgr.HandleList)

	// Sessions are running workspace instances; templates are the configured
	// blueprints shown in the login workspace picker.
	protected.HandleFunc("GET /api/sessions", wsMgr.HandleSessionsList)
	protected.Handle("POST /api/sessions", re(http.HandlerFunc(wsMgr.HandleSessionCreate)))
	protected.Handle("DELETE /api/sessions/{id}", re(http.HandlerFunc(wsMgr.HandleSessionClose)))

	// Creating a workspace is editor+ only (same rationale as /api/folder/open);
	// the requested root is validated against the allowed base in HandleCreate.
	protected.Handle("POST /api/workspaces", re(http.HandlerFunc(wsMgr.HandleCreate)))
	protected.HandleFunc("GET /api/workspaces/{id}", wsMgr.HandleGet)
	protected.Handle("DELETE /api/workspaces/{id}", re(http.HandlerFunc(wsMgr.HandleClose))) // editor+ only: closing a workspace is a mutating/DoS-capable action

	// Per-user tab_view_states (window layout) keyed by session context.
	protected.HandleFunc("GET /api/workspaces/{id}/tab_sessions", wsMgr.HandleTabSessionList)
	protected.HandleFunc("GET /api/workspaces/{id}/tab_sessions/{name}", wsMgr.HandleTabSessionGet)
	protected.Handle("PUT /api/workspaces/{id}/tab_sessions/{name}", re(http.HandlerFunc(wsMgr.HandleTabSessionPut)))
	protected.Handle("DELETE /api/workspaces/{id}/tab_sessions/{name}", re(http.HandlerFunc(wsMgr.HandleTabSessionDelete)))

	// Per-workspace service routes. Each resolves {id} -> Workspace and dispatches to a
	// handler bound to that workspace's isolated workspace. The legacy /api/files,
	// /api/git, /api/search routes below remain (default workspace) until the frontend
	// is migrated to workspace-scoped paths.
	rs := wsMgr.Scoped
	// files
	protected.HandleFunc("GET /api/workspaces/{id}/files", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().List }))
	protected.HandleFunc("GET /api/workspaces/{id}/files/tree", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Tree }))
	protected.HandleFunc("GET /api/workspaces/{id}/files/read", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Read }))
	protected.HandleFunc("GET /api/workspaces/{id}/files/raw", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Raw }))
	// Tail a log file (workspace-relative or absolute inside the workspace) for
	// the UI log_view tab. Read-only, same path guards as files/read.
	protected.HandleFunc("GET /api/workspaces/{id}/log", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Tail }))
	protected.Handle("PUT /api/workspaces/{id}/files/write", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Write })))
	protected.Handle("POST /api/workspaces/{id}/files/create", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Create })))
	protected.Handle("DELETE /api/workspaces/{id}/files/delete", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Delete })))
	protected.Handle("POST /api/workspaces/{id}/files/rename", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Rename })))
	protected.Handle("POST /api/workspaces/{id}/files/copy", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Copy })))
	protected.Handle("POST /api/workspaces/{id}/files/format", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Files().Format })))
	// git
	protected.HandleFunc("GET /api/workspaces/{id}/git/status", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Status }))
	protected.HandleFunc("GET /api/workspaces/{id}/git/log", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Log }))
	protected.HandleFunc("GET /api/workspaces/{id}/git/diff", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Diff }))
	protected.Handle("POST /api/workspaces/{id}/git/stage", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Stage })))
	protected.Handle("POST /api/workspaces/{id}/git/unstage", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Unstage })))
	protected.Handle("POST /api/workspaces/{id}/git/commit", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Commit })))
	protected.HandleFunc("GET /api/workspaces/{id}/git/branches", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Branches }))
	protected.Handle("POST /api/workspaces/{id}/git/checkout", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Checkout })))
	protected.Handle("POST /api/workspaces/{id}/git/branch", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().CreateBranch })))
	protected.Handle("POST /api/workspaces/{id}/git/branch/delete", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().DeleteBranch })))
	protected.Handle("POST /api/workspaces/{id}/git/fetch", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Fetch })))
	protected.Handle("POST /api/workspaces/{id}/git/pull", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Pull })))
	protected.Handle("POST /api/workspaces/{id}/git/push", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Push })))
	protected.HandleFunc("GET /api/workspaces/{id}/git/remotes", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Remotes }))
	protected.Handle("POST /api/workspaces/{id}/git/discard", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Discard })))
	protected.HandleFunc("GET /api/workspaces/{id}/git/stash", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().StashList }))
	protected.Handle("POST /api/workspaces/{id}/git/stash", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().StashPush })))
	protected.Handle("POST /api/workspaces/{id}/git/stash/pop", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().StashPop })))
	protected.Handle("POST /api/workspaces/{id}/git/stash/drop", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().StashDrop })))
	protected.HandleFunc("GET /api/workspaces/{id}/git/commit-diff", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().CommitDiff }))
	protected.HandleFunc("GET /api/workspaces/{id}/git/conflict", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().ConflictRegions }))
	protected.Handle("POST /api/workspaces/{id}/git/conflict/resolve", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().ConflictResolve })))
	protected.Handle("POST /api/workspaces/{id}/git/remotes/add", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().RemoteAdd })))
	protected.Handle("POST /api/workspaces/{id}/git/remotes/remove", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().RemoteRemove })))
	protected.Handle("POST /api/workspaces/{id}/git/stage-hunk", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().StageHunk })))
	// search
	protected.HandleFunc("GET /api/workspaces/{id}/search", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Search().Search }))
	protected.HandleFunc("GET /api/workspaces/{id}/search/replace-preview", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Search().ReplacePreview }))
	protected.Handle("POST /api/workspaces/{id}/search/replace", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Search().ReplaceApply })))
	// file-watch SSE (one fsnotify watcher per workspace)
	protected.HandleFunc("GET /api/workspaces/{id}/watch", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Watcher().HandleSSE }))
	// terminal (shared PTY sessions per workspace) + lsp (language servers per workspace)
	protected.HandleFunc("GET /api/workspaces/{id}/terminal/sessions", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Terminal().ListSessions }))
	protected.HandleFunc("GET /api/workspaces/{id}/terminal/next-id", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Terminal().HandleNextTermID }))
	protected.Handle("GET /api/workspaces/{id}/terminal", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Terminal().HandleWS }))) // viewers get no shell
	// Close a single terminal PTY by client id. Demoted to a plain detach when
	// other viewers are still attached, so closing the tab doesn't kill the shared shell.
	protected.Handle("POST /api/workspaces/{id}/terminal/close", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Terminal().HandleClose })))
	// Tasks (<data-dir>/tasks.json + trusted project .wede/tasks.json) — run client-side
	// in a terminal, which is itself editor-gated.
	protected.HandleFunc("GET /api/workspaces/{id}/tasks", rs(func(ws *workspace.Workspace) http.HandlerFunc { return tasks.Handler(ws.Root()) }))
	// Workspace trust (owner-only) — gates running commands from a workspace's
	// committed .wede/ tooling config.
	trustFn := func(ws *workspace.Workspace) http.HandlerFunc { return trust.Handler(ws.Root()) }
	protected.Handle("GET /api/workspaces/{id}/trust", ro(rs(trustFn)))
	protected.Handle("POST /api/workspaces/{id}/trust", ro(rs(trustFn)))
	protected.Handle("DELETE /api/workspaces/{id}/trust", ro(rs(trustFn)))
	protected.HandleFunc("GET /api/workspaces/{id}/lsp/available", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.LSP().HandleAvailable }))
	// Debug Adapter Protocol — listing is read-only; the debug session WS runs code,
	// so it is editor-gated.
	protected.HandleFunc("GET /api/workspaces/{id}/dap/available", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.DAP().HandleAvailable }))
	protected.Handle("GET /api/workspaces/{id}/dap", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.DAP().HandleWS })))
	protected.Handle("GET /api/workspaces/{id}/lsp", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.LSP().HandleWS }))) // editor+ only: spawns language server process (RCE-equivalent)
	// collaboration socket (presence: roster + cursors)
	protected.HandleFunc("GET /api/workspaces/{id}/collab", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Collab().HandleWS }))
	// CRDT document sync+awareness (ygo provider). {room...} is the file's
	// workspace-relative path; the provider reads it via r.PathValue("workspace").
	// Editor+ only: the doc socket drives DiskPersistence write-back to files, so
	// viewers must not be able to connect and overwrite workspace files.
	protected.Handle("GET /api/workspaces/{id}/doc/{room...}", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.DocServer().ServeHTTP })))
	// git tools (blame/tags read-only; cherry-pick/revert/reset/merge/tag mutate -> RequireEditor)
	protected.HandleFunc("GET /api/workspaces/{id}/git/blame", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Blame }))
	protected.HandleFunc("GET /api/workspaces/{id}/git/tags", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Tags }))
	protected.Handle("POST /api/workspaces/{id}/git/cherry-pick", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().CherryPick })))
	protected.Handle("POST /api/workspaces/{id}/git/revert", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Revert })))
	protected.Handle("POST /api/workspaces/{id}/git/reset", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Reset })))
	protected.Handle("POST /api/workspaces/{id}/git/merge", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().Merge })))
	protected.Handle("POST /api/workspaces/{id}/git/tag", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().TagCreate })))
	protected.Handle("POST /api/workspaces/{id}/git/tag/delete", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Git().TagDelete })))
	// comprehensive search: filename mode
	protected.HandleFunc("GET /api/workspaces/{id}/search/files", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.Search().SearchFiles }))
	// workspace chat (live + .wede/chat.md + git activity); ?channel=public|private
	// No RequireEditor: chat is a deliberately public channel — any authenticated
	// role (viewers included) may read and post. Viewers persist only to the public
	// chat.md, not to any other file; inbound text is control-char sanitised so a
	// post can never inject extra log lines. See internal/chat package doc.
	protected.HandleFunc("GET /api/workspaces/{id}/chat", rs(func(ws *workspace.Workspace) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { ws.Chat(r.URL.Query().Get("channel")).HandleWS(w, r) }
	}))
	// .wede location — which workspace folder hosts .wede (owner-only; PUT moves it)
	protected.Handle("GET /api/workspaces/{id}/wede-location", ro(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.HandleWedeLocationGet })))
	protected.Handle("PUT /api/workspaces/{id}/wede-location", ro(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.HandleWedeLocationSet })))
	// built-in API client (Postman-style); requests saved under <wede>/requests/
	protected.HandleFunc("GET /api/workspaces/{id}/apiclient", rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().Tree }))
	protected.Handle("POST /api/workspaces/{id}/apiclient/send", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().Send })))
	protected.Handle("PUT /api/workspaces/{id}/apiclient/item", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().SaveItem })))
	protected.Handle("DELETE /api/workspaces/{id}/apiclient/item", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().DeleteItem })))
	protected.Handle("PUT /api/workspaces/{id}/apiclient/environment", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().SaveEnvironment })))
	protected.Handle("DELETE /api/workspaces/{id}/apiclient/environment", re(rs(func(ws *workspace.Workspace) http.HandlerFunc { return ws.APIClient().DeleteEnvironment })))

	// Legacy default-workspace routes (/api/files, /api/git, /api/search,
	// /api/watch, /api/terminal, /api/lsp) have been removed: the frontend's
	// authFetch now rewrites them to /api/workspaces/{activeId}/... so every
	// request follows the focused workspace.

	mux.Handle("/api/", authHandler.Middleware(wsMgr.AccessControl(protected)))

	// Standalone marketing site (landing + docs viewer) for wede.vulos.org,
	// mounted at /site/* so it never shadows the IDE app at / (behind sign-in).
	// The embedded docs viewer fetches ./docs/<slug>.md from this same route.
	// Cloud-only: a local self-hosted wede leaves this off (cfg.ServeLanding).
	if cfg.ServeLanding {
		if siteHandler := newSiteHandler(); siteHandler != nil {
			mux.Handle("/site/", http.StripPrefix("/site/", siteHandler))
			mux.HandleFunc("/site", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/site/", http.StatusMovedPermanently)
			})
		}
	}

	// Third-party notices, served publicly (before the auth gate) so anyone
	// running or evaluating wede can read them. wede redistributes MIT/BSD/ISC/
	// Apache-2.0/MPL-2.0/OFL-1.1 code — Go modules in this binary, the bundled
	// React IDE, and the webfonts — whose licences require the notice to travel
	// with the copy. Regenerate with ./scripts/gen-notices.sh.
	if notices := licensesTxt(); len(notices) > 0 {
		mux.HandleFunc("GET /licenses.txt", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Write(notices) //nolint:errcheck
		})
	}

	// Frontend handler - provided by frontend_embed.go or frontend_dev.go
	frontendHandler := newFrontendHandler()

	// GET /login always serves the SPA so the React login form is reachable from
	// logged-out visitors who click "Sign in" on the marketing landing.
	mux.HandleFunc("GET /login", frontendHandler)

	// Auth-gated root: logged-out browser visits get the marketing landing (200);
	// authenticated visits (bearer token header, ?token=, or wede_session cookie)
	// are served the IDE frontend. The landing is cloud-only (cfg.ServeLanding);
	// when it's off, / always serves the SPA (login form when logged out) so the
	// app's own /assets/* are never shadowed by landing HTML.
	var landingHTML []byte
	if cfg.ServeLanding {
		if raw := siteIndexHTML(); len(raw) > 0 {
			// Inject <base href="/site/"> so ./assets/… refs in the landing resolve to
			// /site/assets/… (already mounted at /site/).
			landingHTML = []byte(strings.Replace(string(raw), "<head>", `<head><base href="/site/">`, 1))
		}
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if authHandler.IsAuthenticated(r) {
			frontendHandler(w, r)
			return
		}
		if len(landingHTML) == 0 {
			// No site HTML available — fall back to the SPA (shows login form).
			frontendHandler(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(landingHTML) //nolint:errcheck
	})

	host := cfg.Host
	if host == "" {
		host = "127.0.0.1" // safe default: loopback only
	}
	addr := host + ":" + cfg.Port
	log.Printf("wede %s running on http://%s", Version, addr)
	if rootFolder.HasWorkspace() {
		log.Printf("workspace: %s", rootFolder.Current())
	} else {
		log.Printf("no default workspace - open a folder from the UI")
	}
	if cfg.FrameAncestors != "" {
		log.Printf("embed mode: frame-ancestors %s", cfg.FrameAncestors)
	}
	if len(os.Args) == 1 {
		log.Printf("tip: run with a path to open directly: ./wede /path/to/project")
	}

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		if err := wsMgr.FlushTabSessions(); err != nil {
			log.Printf("tab session persistence shutdown flush: %v", err)
		}
		if tunnelMgr != nil {
			tunnelMgr.Close()
		}
		os.Exit(0)
	}()

	if err := http.ListenAndServe(addr, securityHeaders(cfg, mux)); err != nil {
		log.Fatal(err)
	}
}

func registerRRControlRoutes(mux *http.ServeMux, handler http.Handler) {
	mux.Handle("/rrcontrol/", http.StripPrefix("/rrcontrol", handler))
	redirect := func(target string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			location := target
			if r.URL.RawQuery != "" {
				location += "?" + r.URL.RawQuery
			}
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
	}
	mux.HandleFunc("GET /remote-control", redirect("rrcontrol/remote-control"))
	mux.HandleFunc("GET /test-page", redirect("rrcontrol/test-page"))
}

func templatesFrom(c *config.Config, bootPath string) map[string]workspace.Template {
	def := c.Defaults.Timeout()
	out := make(map[string]workspace.Template, len(c.Workspaces))
	for name, w := range c.Workspaces {
		path := strings.TrimSpace(w.Path)
		if path == "" {
			path = "."
		}
		// Expand leading ~ to the user's home directory
		path = expandTilde(path)
		out[name] = workspace.Template{
			Name: name, Path: path, TimeoutSecs: w.EffectiveTimeout(def), LSP: append([]string(nil), w.LSP...),
			VisibleTo:           append([]string(nil), w.VisibleTo...),
			Lock:                w.Lock,
			LegacyOpenToAnybody: w.LegacyOpenToAnybody,
			VisibleTabTypes:     w.EffectiveVisibleTabTypes(c.VisibleTabTypes),
		}
	}
	if len(out) == 0 && bootPath != "" {
		out["default"] = workspace.Template{Name: "default", Path: expandTilde(bootPath), TimeoutSecs: def}
	}
	return out
}

// expandTilde replaces a leading ~ or ~/ with the user's home directory.
// Returns the path unchanged if it doesn't start with ~ or if the home
// directory cannot be determined.
func expandTilde(p string) string {
	if !strings.HasPrefix(p, "~") {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		if p == "~" {
			return home
		}
		return home + p[1:]
	}
	return p
}
