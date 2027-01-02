package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPhone(t *testing.T) {
	homeDir = t.TempDir()
	a, e := folder(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = apply(a); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(a.Path, "C4-Analysis", "day--1")
	os.MkdirAll(p, 0700)
	for _, n := range []string{"finished.txt", "Report.html", "C4-Share.zip", "clip-01-1.0s.mp4", "secret"} {
		os.WriteFile(filepath.Join(p, n), []byte("hello"), 0600)
	}
	os.WriteFile(filepath.Join(p, "finished.txt"), []byte("1.5|false|0|rlog.zst-1-12345;"), 0600)
	host := "192.168.1.5:8746"
	h := mobileHandler(host, "1234567890")
	var cookie *http.Cookie
	call := func(method, path, body string, expected int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != expected {
			t.Fatal(path, w.Code, w.Body.String())
		}
		return w
	}
	base := "/report/" + a.ID + "/day--1/"
	call("GET", base+"Report.html", "", 403)
	call("POST", "/pair", "bad", 403)
	cookie = call("POST", "/pair", "1234567890", 204).Result().Cookies()[0]
	call("POST", "/pair", "1234567890", 403)
	if !strings.Contains(call("POST", "/status", "", 200).Body.String(), "day--1") {
		t.Fatal("missing report")
	}
	for _, n := range []string{"Report.html", "C4-Share.zip", "clip-01-1.0s.mp4"} {
		call("GET", base+n, "", 200)
	}
	call("GET", base+"secret", "", 404)
	call("GET", base+"../settings.json", "", 404)
	x := phoneChange{Slot: "mac", ID: a.ID, Current: a.ID, GB: 80, Loop: true}
	if changeDestination(x) == nil {
		t.Fatal("missing confirm")
	}
	x.Confirm = true
	b, _ := json.Marshal(x)
	call("POST", "/save", string(b), 200)
	if config().GB != 80 {
		t.Fatal(config())
	}
	os.Remove(mark(a.Path))
	if changeDestination(x) == nil {
		t.Fatal("offline write")
	}
	call("GET", base+"Report.html", "", 404)
}
