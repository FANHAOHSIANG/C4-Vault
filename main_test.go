package main

import (
	"archive/zip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const seg = "00000002--2222222222--22"

var parked atomic.Bool
var slow atomic.Bool

func mock(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.Contains(p, "forced_offroad") {
		fmt.Fprintf(w, `{"ok":true,"can_toggle":%t}`, parked.Load())
		return
	}
	if strings.Contains(p, "routes") {
		fmt.Fprint(w, `{"ok":true,"routes":[{"route":"00000002--2222222222","routeStartEpoch":1798761600,"segmentFolders":["00000002--2222222222--22","00000002--2222222222--21"],"segmentTimes":{"00000002--2222222222--22":{"startEpoch":1798762920,"endEpoch":1798762980},"00000002--2222222222--21":{"startEpoch":1798762860,"endEpoch":1798762920}}}]}`)
		return
	}
	k := filepath.Base(p)
	if strings.Contains(p, "--21/driver") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=\""+seg+"--"+names[k][0]+"\"")
	w.Header().Set("Content-Length", "1048576")
	if r.Method != "HEAD" {
		if slow.Load() {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			time.Sleep(1600 * time.Millisecond)
		}
		w.Write(make([]byte, 1048576))
	}
}
func TestBackup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(mock))
	defer server.Close()
	base = server.URL + "/"
	root = t.TempDir()
	homeDir = t.TempDir()
	a1, err := folder(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = apply(a1); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	i := Item{seg, "road"}
	parked.Store(false)
	if _, e := transfer(ctx, i); e == nil {
		t.Fatal("park")
	}
	parked.Store(true)
	slow.Store(true)
	time.AfterFunc(time.Millisecond*250, func() { parked.Store(false) })
	if _, e := transfer(ctx, i); e == nil {
		t.Fatal("moving")
	}
	files, _ := os.ReadDir(filepath.Join(root, seg))
	if len(files) > 0 {
		t.Fatal("partial file")
	}
	parked.Store(true)
	slow.Store(false)
	a := []Item{}
	for k := range names {
		it := Item{seg, k}
		a = append(a, it)
		x, e := transfer(ctx, it)
		if e != nil || !x.Local {
			t.Fatal(e)
		}
	}
	x, e := transfer(ctx, i)
	if e != nil || !x.Local {
		t.Fatal("duplicate")
	}
	x, e = Item{"00000002--2222222222--21", "driver"}.inspect(ctx)
	if e != nil || x.Size != 0 {
		t.Fatal("missing")
	}
	d, e := pack(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	z, e := zip.OpenReader(filepath.Join(d, "C4-001.zip"))
	if e != nil || len(z.File) != 4 {
		t.Fatal("zip")
	}
	z.Close()
	for _, it := range a {
		os.Truncate(filepath.Join(root, it.S, names[it.K][0]), 120000000)
	}
	d, e = pack(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	fs, _ := os.ReadDir(d)
	if len(fs) != 2 {
		t.Fatal("split")
	}
	for _, f := range fs {
		st, _ := f.Info()
		if st.Size() > 450000000 {
			t.Fatal("limit")
		}
	}
}
func TestBrowser(t *testing.T) {
	if os.Getenv("BROWSER_TEST") != "yes" {
		t.Skip()
	}
	parked.Store(true)
	server := httptest.NewServer(http.HandlerFunc(mock))
	base = server.URL + "/"
	main()
}

func TestDriveDisk(t *testing.T) {
	homeDir = t.TempDir()
	parent := t.TempDir()
	a, e := folder(parent)
	if e != nil {
		t.Fatal(e)
	}
	a.Auto = true
	a.Drive = true
	a.Loop = true
	a.GB = 1
	a.Rate = 2
	a.Kinds = []string{"rlog"}
	if e = apply(a); e != nil {
		t.Fatal(e)
	}
	var health atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/forced_offroad":
			fmt.Fprint(w, `{"ok":true,"can_toggle":false,"reason":"park_required"}`)
		case "/vault/transport":
			http.NotFound(w, r)
		case "/egpu/model":
			fmt.Fprintf(w, `{"jetlink":{"state":"ready","severity":"ok","fresh":%t}}`, health.Load())
		default:
			mock(w, r)
		}
	}))
	defer server.Close()
	base = server.URL + "/"
	ctx := context.Background()
	if automatic(ctx) == nil {
		t.Fatal("stale health")
	}
	health.Store(true)
	start := time.Now()
	if e = automatic(ctx); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) < time.Second || usage() != 2097152 {
		t.Fatal("rate or file size", time.Since(start), usage())
	}
	if e = automatic(ctx); e != nil || usage() != 2097152 {
		t.Fatal("incremental")
	}
	if err := os.Rename(root, root+"-offline"); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(root, 0700)
	os.WriteFile(mark(root), []byte(uid()), 0600)
	if online() {
		t.Fatal("wrong device")
	}
	if _, err := transferMode(ctx, Item{seg, "wide"}, true); err == nil {
		t.Fatal("wrong device write")
	}
	os.Remove(mark(root))
	os.Remove(root)
	os.Rename(root+"-offline", root)
	if !online() {
		t.Fatal("replug")
	}
	other := filepath.Join(root, strings.TrimSuffix(seg, "22")+"21", "other.txt")
	os.WriteFile(other, []byte("keep"), 0600)
	if e = room(ctx, "next--23", 998500000); e != nil {
		t.Fatal(e)
	}
	if usage() != 1048576 || !hist.Retired[strings.TrimSuffix(seg, "22")+"21"] {
		t.Fatal("rotation")
	}
	if _, e = os.Stat(other); e != nil {
		t.Fatal("unrelated")
	}
	if e = apply(a); e != nil {
		t.Fatal(e)
	}
	if e = automatic(ctx); e != nil || usage() != 1048576 {
		t.Fatal("retired restored")
	}
	slow.Store(true)
	defer slow.Store(false)
	mount := root
	detached := make(chan error, 1)
	time.AfterFunc(200*time.Millisecond, func() { detached <- os.Rename(mount, mount+"-gone") })
	if _, e = transferMode(ctx, Item{seg, "wide"}, true); e == nil {
		t.Fatal("detach")
	}
	if err := <-detached; err != nil {
		t.Fatal(err)
	}
	if _, e = os.Stat(root); !os.IsNotExist(e) {
		t.Fatal("fallback")
	}
}
func TestLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if installed() || setLogin(true, "/tmp/other") == nil {
		t.Fatal("unsafe path")
	}
	if e := setLogin(true, appBin); e != nil || !installed() {
		t.Fatal(e)
	}
	if !silent([]string{"--background"}) || silent(nil) {
		t.Fatal("flag")
	}
	if e := setLogin(false, appBin); e != nil || installed() {
		t.Fatal(e)
	}
	os.WriteFile(agentPath(), []byte("other"), 0600)
	if setLogin(false, appBin) == nil || setLogin(true, appBin) == nil {
		t.Fatal("foreign file")
	}
}
