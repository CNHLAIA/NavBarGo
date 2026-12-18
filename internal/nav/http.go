package nav

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

type App struct {
	store         *Store
	web           fs.FS
	origins       map[string]*url.URL
	loginMu       sync.Mutex
	failures      int
	failureWindow time.Time
	icons         *iconService
	handler       http.Handler
}

const sessionCookie = "navbargo_session"

func parseOrigin(rawURL string) (*url.URL, error) {
	canonical, err := normalizeURL(rawURL)
	if err != nil {
		return nil, err
	}
	origin, err := url.Parse(canonical)
	if err != nil || origin.User != nil || origin.Path != "/" || origin.RawPath != "" || origin.ForceQuery || origin.RawQuery != "" || origin.Fragment != "" {
		return nil, errors.New("expected an HTTP origin without credentials, path, query, or fragment")
	}
	origin.Path = ""
	return origin, nil
}

func Handler(store *Store, web fs.FS, publicURL, lanURL string) (http.Handler, error) {
	return NewApp(store, web, publicURL, lanURL)
}

func NewApp(store *Store, web fs.FS, publicURL, lanURL string) (*App, error) {
	return newAppWithFetcher(store, web, publicURL, lanURL, nil)
}

func newAppWithFetcher(store *Store, web fs.FS, publicURL, lanURL string, fetcher iconFetcher) (*App, error) {
	public, err := parseOrigin(publicURL)
	if err != nil {
		return nil, fmt.Errorf("invalid public URL: %w", err)
	}
	host := public.Hostname()
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if public.Scheme != "https" && !local {
		return nil, errors.New("public URL must use HTTPS outside localhost")
	}
	origins := map[string]*url.URL{public.Host: public}
	if lanURL != "" {
		lan, err := parseOrigin(lanURL)
		if err != nil {
			return nil, fmt.Errorf("invalid LAN URL: %w", err)
		}
		ip, err := netip.ParseAddr(lan.Hostname())
		if err != nil || !ip.Is4() || !ip.IsPrivate() || lan.Scheme != "http" {
			return nil, errors.New("LAN URL must use HTTP with a private IPv4 address")
		}
		if lan.Host == public.Host {
			return nil, errors.New("public and LAN URLs must use different hosts")
		}
		origins[lan.Host] = lan
	}
	app := &App{store: store, web: web, origins: origins, icons: newIconService(store, fetcher)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := store.db.PingContext(r.Context()); err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { app.writeLogin(w, http.StatusOK, "") })
	mux.HandleFunc("POST /login", app.login)
	mux.HandleFunc("GET /{$}", app.home)
	mux.HandleFunc("GET /collection", app.home)
	mux.HandleFunc("GET /assets/{name}", app.asset)
	mux.HandleFunc("GET /api/session", app.ownerAPI(func(w http.ResponseWriter, r *http.Request, session ownerSession) {
		writeJSON(w, http.StatusOK, map[string]string{"csrf": session.csrf, "extensionOrigin": public.String()})
	}))
	mux.HandleFunc("POST /api/logout", app.ownerAPI(app.logout))
	mux.HandleFunc("POST /api/selection/urls", app.ownerAPI(app.selectionURLs))
	mux.HandleFunc("POST /api/command", app.ownerAPI(app.command))
	mux.HandleFunc("POST /api/import", app.ownerAPI(app.importLibrary))
	mux.HandleFunc("GET /api/view", app.ownerAPI(app.view))
	mux.HandleFunc("GET /api/icons/{id}", app.ownerAPI(app.icon))
	mux.HandleFunc("POST /api/icons/{id}/refresh", app.ownerAPI(app.refreshIcon))
	mux.HandleFunc("GET /api/icon-jobs/preview", app.ownerAPI(app.previewIconJob))
	mux.HandleFunc("POST /api/icon-jobs", app.ownerAPI(app.startIconJob))
	mux.HandleFunc("GET /api/icon-jobs/current", app.ownerAPI(app.currentIconJob))
	mux.HandleFunc("GET /api/library", app.ownerAPI(app.readLibrary))
	mux.HandleFunc("PUT /api/library", app.ownerAPI(app.writeLibrary))
	mux.HandleFunc("POST /api/library/delete", app.ownerAPI(app.deleteItems))
	mux.HandleFunc("GET /api/library/export", app.ownerAPI(app.exportLibrary))
	mux.HandleFunc("GET /api/extension/package", app.ownerAPI(app.extensionPackage))
	mux.HandleFunc("GET /api/extension-keys", app.ownerAPI(app.listKeys))
	mux.HandleFunc("POST /api/extension-keys", app.ownerAPI(app.createKey))
	mux.HandleFunc("DELETE /api/extension-keys/{id}", app.ownerAPI(app.deleteKey))
	mux.HandleFunc("GET /api/extension/folders", app.extensionAPI(app.extensionFolders))
	mux.HandleFunc("POST /api/extension/bookmarks", app.extensionAPI(app.extensionBookmark))
	app.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https: http:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path != "/healthz" && app.originForRequest(r) == nil {
			problem(w, http.StatusBadRequest, "访问地址未配置")
			return
		}
		mux.ServeHTTP(w, r)
	})
	return app, nil
}

func (app *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	app.handler.ServeHTTP(w, r)
}

func (app *App) StartIcons(ctx context.Context) error {
	return app.icons.start(ctx)
}

func (app *App) StopIcons() {
	app.icons.stop()
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func problem(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"message": message})
}

func fail(w http.ResponseWriter, err error) {
	var invalid invalidLibrary
	switch {
	case errors.Is(err, errConflict):
		problem(w, http.StatusConflict, err.Error())
	case errors.As(err, &invalid):
		problem(w, http.StatusUnprocessableEntity, invalid.Error())
	default:
		log.Printf("request failed: %v", err)
		problem(w, http.StatusInternalServerError, "服务端暂时无法完成请求")
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		err = decoder.Decode(new(any))
		if err == io.EOF {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		problem(w, http.StatusRequestEntityTooLarge, "请求内容超出大小限制")
	} else {
		problem(w, http.StatusBadRequest, "请求格式不正确")
	}
	return false
}

func (app *App) originForRequest(r *http.Request) *url.URL {
	return app.origins[strings.ToLower(r.Host)]
}

func (app *App) sameOrigin(r *http.Request) bool {
	origin := app.originForRequest(r)
	return origin != nil && r.Header.Get("Origin") == origin.String()
}

func (app *App) currentSession(r *http.Request) (ownerSession, error) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return ownerSession{}, sql.ErrNoRows
	}
	return app.store.session(r.Context(), cookie.Value)
}

func (app *App) ownerAPI(next func(http.ResponseWriter, *http.Request, ownerSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, err := app.currentSession(r)
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusUnauthorized, "请重新登录")
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !app.sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(session.csrf)) != 1 {
				problem(w, http.StatusForbidden, "请求来源校验失败")
				return
			}
		}
		next(w, r, session)
	}
}

func (app *App) extensionAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		err := app.store.checkExtensionKey(r.Context(), token)
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusUnauthorized, "扩展授权失效，请重新授权")
		} else if err != nil {
			fail(w, err)
		} else {
			next(w, r)
		}
	}
}

func (app *App) home(w http.ResponseWriter, r *http.Request) {
	if _, err := app.currentSession(r); errors.Is(err, sql.ErrNoRows) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	} else if err != nil {
		fail(w, err)
		return
	}
	http.ServeFileFS(w, r, app.web, "index.html")
}

func (app *App) asset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	isBrandAsset := name == "brand.svg" || name == "favicon-16.png"
	if path.Base(name) != name || (!isBrandAsset && path.Ext(name) != ".js" && path.Ext(name) != ".css") {
		http.NotFound(w, r)
		return
	}
	http.ServeFileFS(w, r, app.web, name)
}

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>登录 · NavBarGo</title>
<link rel="icon" type="image/svg+xml" sizes="any" href="/assets/brand.svg"><link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png"><link rel="stylesheet" href="/assets/styles.css"></head>
<body class="login-page"><main class="login-card"><div class="brand"><span class="brand-icon" aria-hidden="true"></span>NavBarGo</div>
<form class="editor" method="post" action="/login"><h1>登录收藏夹</h1>
{{if .}}<p class="form-error" role="alert">{{.}}</p>{{end}}
<label>账号<input name="name" autocomplete="username" required></label><label>密码<input name="password" type="password" autocomplete="current-password" required></label>
<button class="primary" type="submit">登录</button></form></main></body></html>`))

func (app *App) writeLogin(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginPage.Execute(w, message)
}

func (app *App) login(w http.ResponseWriter, r *http.Request) {
	if !app.sameOrigin(r) {
		app.writeLogin(w, http.StatusForbidden, "请求来源校验失败")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		app.writeLogin(w, http.StatusBadRequest, "请求格式不正确")
		return
	}
	app.loginMu.Lock()
	defer app.loginMu.Unlock()
	now := time.Now()
	if now.After(app.failureWindow) {
		app.failures = 0
		app.failureWindow = now.Add(time.Minute)
	}
	if app.failures >= 10 {
		w.Header().Set("Retry-After", "60")
		app.writeLogin(w, http.StatusTooManyRequests, "尝试次数过多，请稍后重试")
		return
	}
	token, err := app.store.signIn(r.Context(), r.PostForm.Get("name"), r.PostForm.Get("password"))
	if errors.Is(err, errCredentials) {
		app.failures++
		app.writeLogin(w, http.StatusUnauthorized, errCredentials.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	app.failures = 0
	app.setSessionCookie(w, r, token, int(sessionLifetime/time.Second))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (app *App) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	secure := app.originForRequest(r).Scheme == "https"
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", Secure: secure, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

func (app *App) logout(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	cookie, _ := r.Cookie(sessionCookie)
	if err := app.store.signOut(r.Context(), cookie.Value); err != nil {
		fail(w, err)
		return
	}
	app.setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) readLibrary(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	state, err := app.store.Snapshot(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (app *App) writeLibrary(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var submitted Snapshot
	if !readJSON(w, r, &submitted, maxBody) {
		return
	}
	state, err := app.store.Replace(r.Context(), submitted)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (app *App) deleteItems(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var request struct {
		Revision    *int64   `json:"revision"`
		BookmarkIDs []string `json:"bookmarkIds"`
		FolderID    string   `json:"folderId"`
	}
	if !readJSON(w, r, &request, 3<<20) {
		return
	}
	if request.Revision == nil {
		problem(w, 400, "缺少确认时的收藏版本")
		return
	}
	revision, err := app.store.DeleteItems(r.Context(), *request.Revision, request.BookmarkIDs, request.FolderID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"revision": revision})
}

func (app *App) exportLibrary(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	state, err := app.store.Snapshot(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	display := r.URL.Query().Get("format") == "display"
	name := "navbargo-bookmarks.html"
	if display {
		name = "navbargo-view.html"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	writeExport(w, state.Library, display)
}

func (app *App) listKeys(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	keys, err := app.store.extensionKeys(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (app *App) extensionPackage(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	w.Header().Set("Content-Disposition", `attachment; filename="navbargo-extension.zip"`)
	http.ServeFileFS(w, r, app.web, "navbargo-extension.zip")
}

func (app *App) createKey(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var request struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &request, 2048) {
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" || len(name) > 192 {
		problem(w, http.StatusUnprocessableEntity, "请输入扩展名称")
		return
	}
	key, token, err := app.store.issueExtensionKey(r.Context(), name)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		ExtensionKey
		Token string `json:"token"`
	}{key, token})
}

func (app *App) deleteKey(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	if err := app.store.revokeExtensionKey(r.Context(), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) extensionFolders(w http.ResponseWriter, r *http.Request) {
	folders, err := listFolders(r.Context(), app.store.db)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("NavBarGo-Bookmark-Icon-URL", "1")
	writeJSON(w, http.StatusOK, folders)
}

func (app *App) extensionBookmark(w http.ResponseWriter, r *http.Request) {
	var request struct{ URL, Title, Folder, Icon string }
	if !readJSON(w, r, &request, 16<<10) {
		return
	}
	item := Bookmark{
		ID: rand.Text(), URL: request.URL, Title: request.Title, Folder: request.Folder,
		Icon: capturedIconURL(request.Icon),
	}
	_, src, err := app.store.mutateWithIcon(r.Context(), command{Kind: "create-bookmark", Item: item})
	if err != nil {
		fail(w, err)
		return
	}
	app.queueIcon(src)
	writeJSON(w, http.StatusCreated, map[string]string{"id": item.ID})
}
