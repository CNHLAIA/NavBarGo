package nav

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPublicOwnerAndExtension(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())
	if err := store.SetOwner(ctx, "owner", "a-long-test-password"); err != nil {
		t.Fatal(err)
	}
	const origin = "https://nav.example.test"
	handler, err := Handler(store, fstest.MapFS{"index.html": {Data: []byte("收藏主页")}}, origin, "")
	if err != nil {
		t.Fatal(err)
	}

	send := func(method, path, body, csrf, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, origin+path, strings.NewReader(body)).WithContext(ctx)
		request.Header.Set("Origin", origin)
		request.Header.Set("X-CSRF-Token", csrf)
		request.Header.Set("Authorization", bearer)
		if path == "/login" {
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	check := func(r *httptest.ResponseRecorder, code int) {
		t.Helper()
		if r.Code != code {
			t.Fatalf("status %d, expected %d: %s", r.Code, code, r.Body)
		}
	}
	form := url.Values{"name": {"owner"}, "password": {"a-long-test-password"}}
	login := func() *http.Cookie {
		t.Helper()
		response := send("POST", "/login", form.Encode(), "", "", nil)
		check(response, 303)
		cookie := response.Result().Cookies()[0]
		if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatal("missing HTTPS cookie attributes")
		}
		return cookie
	}
	getCSRF := func(cookie *http.Cookie) string {
		t.Helper()
		response := send("GET", "/api/session", "", "", "", cookie)
		check(response, 200)
		var session map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
			t.Fatal(err)
		}
		return session["csrf"]
	}

	for _, path := range []string{"/api/view?route=home", "/api/view?select=1", "/api/icons/bookmark"} {
		check(send("GET", path, "", "", "", nil), 401)
	}
	check(send("GET", "/collection", "", "", "", nil), 303)
	check(send("GET", "/api/library", "", "", "", nil), 401)
	check(send("GET", "/api/library/export", "", "", "", nil), 401)
	check(send("PUT", "/api/library", "{}", "", "", nil), 401)
	check(send("POST", "/api/library/delete", "{}", "", "", nil), 401)
	check(send("POST", "/login", "name=owner&password=wrong", "", "", nil), 401)
	first, second := login(), login()
	check(send("GET", "/collection", "", "", "", first), 200)
	csrf := getCSRF(first)
	check(send("PUT", "/api/library", "{}", "", "", first), 403)
	response := send("POST", "/api/extension-keys", `{"name":"work browser"}`, csrf, "", first)
	check(response, 201)
	var key struct{ ID, Token string }
	if err := json.Unmarshal(response.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	bearer := "Bearer " + key.Token
	for _, path := range []string{"/api/view?route=home", "/api/icons/one"} {
		check(send("GET", path, "", "", bearer, nil), 401)
	}
	for _, path := range []string{"/api/command", "/api/import", "/api/selection/urls"} {
		check(send("POST", path, "{}", "", bearer, nil), 401)
		check(send("POST", path, "{}", "", "", first), 403)
	}
	check(send("GET", "/api/library/export", "", "", bearer, nil), 401)
	unauthorizedFolders := send("GET", "/api/extension/folders", "", "", "", nil)
	check(unauthorizedFolders, http.StatusUnauthorized)
	if unauthorizedFolders.Header().Get("NavBarGo-Bookmark-Icon-URL") != "" {
		t.Fatal("unauthorized directory response unexpectedly advertises icon support")
	}
	foldersResponse := send("GET", "/api/extension/folders", "", "", bearer, nil)
	check(foldersResponse, http.StatusOK)
	var folders []Folder
	if err := json.Unmarshal(foldersResponse.Body.Bytes(), &folders); err != nil || folders == nil || len(folders) != 0 {
		t.Fatalf("unexpected extension folders response: %s, %v", foldersResponse.Body, err)
	}
	if foldersResponse.Header().Get("NavBarGo-Bookmark-Icon-URL") != "1" {
		t.Fatal("missing bookmark icon URL support marker")
	}
	item := `{"url":"https://example.com/a?k=one&v=two","title":"A&B <cite>","folder":""}`
	check(send("POST", "/api/extension/bookmarks", item, "", bearer, nil), 201)
	check(send("POST", "/api/extension/bookmarks", item, "", bearer, nil), 422)
	check(send("DELETE", "/api/extension-keys/"+key.ID, "", csrf, "", first), 204)
	check(send("POST", "/api/extension/bookmarks", item, "", bearer, nil), 401)

	secondView := send("GET", "/api/library", "", "", "", second)
	check(secondView, 200)
	var snapshot Snapshot
	if err := json.Unmarshal(secondView.Body.Bytes(), &snapshot); err != nil || len(snapshot.Library.Bookmarks) != 1 {
		t.Fatalf("unexpected shared library: %+v, %v", snapshot, err)
	}
	iconID := snapshot.Library.Bookmarks[0].ID
	snapshot.Library.Bookmarks[0].Icon = "data:image/png;base64,YQ=="
	snapshot, err = store.Replace(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	icon := send("GET", "/api/icons/"+iconID, "", "", "", second)
	check(icon, 200)
	if icon.Header().Get("Content-Type") != "image/png" || icon.Body.String() != "a" {
		t.Fatal("incorrect icon response")
	}
	check(send("GET", "/api/icons/"+iconID, "", "", bearer, nil), 401)
	for _, format := range []string{"standard", "display"} {
		export := send("GET", "/api/library/export?format="+format, "", "", "", second)
		check(export, 200)
		output, _ := io.ReadAll(export.Result().Body)
		if !strings.Contains(string(output), "A&amp;B &lt;cite&gt;") || !strings.Contains(string(output), "k=one&amp;v=two") {
			t.Fatal("export does not preserve escaped title and URL")
		}
	}
	check(send("POST", "/api/logout", "", csrf, "", first), 204)
	check(send("GET", "/api/library", "", "", "", first), 401)
	deleteBody, err := json.Marshal(map[string]any{"revision": snapshot.Revision, "bookmarkIds": []string{snapshot.Library.Bookmarks[0].ID}})
	if err != nil {
		t.Fatal(err)
	}
	check(send("POST", "/api/library/delete", string(deleteBody), "", "", second), 403)
	deleted := send("POST", "/api/library/delete", string(deleteBody), getCSRF(second), "", second)
	check(deleted, 200)
	var delta map[string]int64
	if err := json.Unmarshal(deleted.Body.Bytes(), &delta); err != nil || len(delta) != 1 || delta["revision"] != snapshot.Revision+1 {
		t.Fatalf("deletion response is not a revision delta: %s", deleted.Body)
	}
	if err := store.SetOwner(ctx, "owner", "another-test-password"); err != nil {
		t.Fatal(err)
	}
	check(send("GET", "/api/library", "", "", "", second), 401)
}

func TestExtensionBookmarkIconURL(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())
	_, token, err := store.issueExtensionKey(ctx, "extension test")
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://nav.example.test"
	handler, err := Handler(store, fstest.MapFS{}, origin, "")
	if err != nil {
		t.Fatal(err)
	}
	save := func(item map[string]string, want int) {
		t.Helper()
		body, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, origin+"/api/extension/bookmarks", strings.NewReader(string(body))).WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("save %s returned %d, want %d: %s", item["url"], response.Code, want, response.Body)
		}
	}

	const favicon = "https://cdn.example.test/mark.png?size=32&theme=dark"
	save(map[string]string{"url": "https://page.example.test/valid", "icon": favicon}, http.StatusCreated)
	save(map[string]string{"url": "https://page.example.test/valid", "icon": "https://cdn.example.test/other.png"}, http.StatusUnprocessableEntity)
	save(map[string]string{"url": "https://page.example.test/old-extension"}, http.StatusCreated)
	longUnicodeIcon := "https://cdn.example.test/" + strings.Repeat("图", 2000) + ".png"
	save(map[string]string{"url": "https://page.example.test/unicode", "icon": longUnicodeIcon}, http.StatusCreated)
	for path, icon := range map[string]string{
		"malformed":   "https://",
		"relative":    "/favicon.ico",
		"data":        "data:image/png;base64,YQ==",
		"credentials": "https://user:pass@cdn.example.test/mark.png",
		"oversize":    "https://cdn.example.test/" + strings.Repeat("a", 8192),
	} {
		save(map[string]string{"url": "https://page.example.test/" + path, "icon": icon}, http.StatusCreated)
	}
	snapshot, err := store.Snapshot(ctx)
	if err != nil || len(snapshot.Library.Bookmarks) != 8 {
		t.Fatalf("unexpected saved bookmarks: %+v, %v", snapshot, err)
	}
	for _, bookmark := range snapshot.Library.Bookmarks {
		want := ""
		switch bookmark.URL {
		case "https://page.example.test/valid":
			want = favicon
		case "https://page.example.test/unicode":
			want = longUnicodeIcon
		}
		if bookmark.Icon != want {
			t.Errorf("bookmark %s has icon %q, want %q", bookmark.URL, bookmark.Icon, want)
		}
	}
}

func TestLANAndPublicLogin(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	const password = "test-pass11"
	if err := store.SetOwner(t.Context(), "owner", "test-pass1"); err == nil {
		t.Fatal("accepted a password shorter than 11 characters")
	}
	if err := store.SetOwner(t.Context(), "owner", password); err != nil {
		t.Fatal(err)
	}
	const public = "https://nav.example.test"
	const lan = "http://10.0.0.25:8080"
	handler, err := Handler(store, fstest.MapFS{}, public, lan)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		address, origin string
		status          int
		secure          bool
	}{
		{lan, lan, http.StatusSeeOther, false},
		{public, public, http.StatusSeeOther, true},
		{lan, public, http.StatusForbidden, false},
		{public, lan, http.StatusForbidden, false},
		{"http://unconfigured.example.test", lan, http.StatusBadRequest, false},
	} {
		request := httptest.NewRequest(http.MethodPost, test.address+"/login", strings.NewReader("name=owner&password="+password))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", test.origin)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.status {
			t.Fatalf("%s from %s returned %d, want %d", test.address, test.origin, response.Code, test.status)
		}
		if test.status == http.StatusSeeOther {
			cookies := response.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Secure != test.secure || !cookies[0].HttpOnly {
				t.Fatalf("unexpected cookie attributes for %s", test.address)
			}
		}
	}
	if _, err := Handler(store, fstest.MapFS{}, public, "http://203.0.113.7"); err == nil {
		t.Fatal("accepted public IP as a LAN URL")
	}
}
