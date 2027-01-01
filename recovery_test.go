package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDynamicLimit(t *testing.T) {
	a := Settings{Rate: 3, TransferRate: 10, ID: "usb"}
	jet := driveState{true, false, 0}
	only := driveState{true, true, 0}
	var m rateManager
	if m.start(a, only) != 5 {
		t.Fatal("starting rate")
	}
	for i := 0; i < 60; i++ {
		m.update(only, 22)
	}
	if m.read("usb").Limit != 10 {
		t.Fatal("did not converge")
	}
	only.rtt = 260 * time.Millisecond
	if m.update(only, 10) != 5 {
		t.Fatal("did not halve on lag")
	}
	only.rtt = 20 * time.Millisecond
	if m.update(only, 1) != 2 || m.update(only, 0) != 1 {
		t.Fatal("slow disk")
	}
	for i := 0; i < 3; i++ {
		m.update(only, 1)
	}
	if m.read("usb").Limit != 2 {
		t.Fatal("recovery")
	}
	if m.start(a, jet) != 3 || m.update(jet, 22) != 3 || m.read("usb").Adaptive {
		t.Fatal("JetLink was accelerated")
	}
	if m.start(a, driveState{}) != 0 {
		t.Fatal("parked transfer throttled")
	}
	a.TransferRate = 20
	a.FixedTransfer = true
	if m.start(a, only) != 20 || m.update(only, 1) != 20 {
		t.Fatal("fixed mode")
	}
	m.reset()
	if m.read("usb").Mode != "" {
		t.Fatal("status not cleared")
	}
}
func TestLimitsMigrationAndMobile(t *testing.T) {
	tripFolder(t)
	a := config()
	a.TransferRate = 0
	a.Rate = 4
	a.FixedTransfer = false
	mustTrip(t, apply(a))
	a = config()
	if a.Rate != 4 || a.TransferRate != 10 || a.FixedTransfer {
		t.Fatal(a)
	}
	x := phoneChange{Slot: "mac", ID: a.ID, Current: a.ID, GB: 75, Auto: true, Rate: 2, TransferRate: 19, FixedTransfer: true}
	mustTrip(t, changeDestination(x))
	var stored Settings
	mustTrip(t, loadJSON("settings.json", &stored))
	if stored.Rate != 2 || stored.TransferRate != 19 || !stored.FixedTransfer || !stored.Auto {
		t.Fatal(stored)
	}
	x.Rate = 6
	if changeDestination(x) == nil {
		t.Fatal("invalid JetLink rate")
	}
	x.Rate = 3
	x.TransferRate = 21
	if changeDestination(x) == nil {
		t.Fatal("invalid USB rate")
	}
	if config().Rate != 2 || config().TransferRate != 19 {
		t.Fatal("bad save")
	}
}

type testCatalog struct {
	sync.Mutex
	routes   []string
	files    map[string][]byte
	requests map[string]int
	fail     string
	ready    bool
	usb      bool
	moving   bool
}

func (x *testCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	x.Lock()
	defer x.Unlock()
	p := r.URL.Path
	x.requests[r.Method+p]++
	switch {
	case p == "/device/forced_offroad":
		if x.moving {
			fmt.Fprint(w, `{"ok":true,"reason":"moving"}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"can_toggle":true}`)
		}
	case p == "/vault/transport":
		mode := "normal"
		if x.usb {
			mode = "transfer"
		}
		fmt.Fprintf(w, `{"ok":true,"current":%q,"pending":%q,"network":true,"ready":%t}`, mode, mode, x.ready)
	case p == "/egpu/model":
		fmt.Fprint(w, `{"jetlink":{"state":"ready","fresh":true,"severity":"ok"}}`)
	case strings.HasPrefix(p, "/dashcam/routes"):
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		// One route per page to force recovery to walk a cursor, including old drives.
		if off >= len(x.routes) {
			fmt.Fprint(w, `{"ok":true,"routes":[]}`)
			return
		}
		segs := strings.Split(x.routes[off], ",")
		id, _, _ := splitSegment(segs[0])
		row := routeSnapshot{Route: id, SegmentFolders: segs[:1], SegmentCount: len(segs), SegmentsHasMore: len(segs) > 1, SegmentsNextOffset: 1}
		json.NewEncoder(w).Encode(indexPage{OK: true, Routes: []routeSnapshot{row}, HasMore: off+1 < len(x.routes), NextOffset: off + 1})
	case strings.HasPrefix(p, "/dashcam/segments/"):
		id := filepath.Base(p)
		for _, route := range x.routes {
			segs := strings.Split(route, ",")
			if strings.HasPrefix(segs[0], id+"--") {
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "route": id, "segments": segs[1:]})
				return
			}
		}
		http.NotFound(w, r)
	case strings.HasPrefix(p, "/dashcam/download/"):
		key := strings.TrimPrefix(p, "/dashcam/download/")
		b, ok := x.files[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		seg, k, _ := strings.Cut(key, "/")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s--%s\"", seg, names[k][0]))
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if r.Method == "HEAD" {
			return
		}
		if x.fail == key {
			w.Write(b[:len(b)/2])
			return
		}
		w.Write(b)
	default:
		http.NotFound(w, r)
	}
}
func catalogFixture(t *testing.T) (*testCatalog, Settings) {
	t.Helper()
	tripFolder(t)
	c := &testCatalog{ready: true, usb: true, files: map[string][]byte{}, requests: map[string]int{}}
	s := httptest.NewServer(c)
	old := base
	base = s.URL + "/"
	t.Cleanup(func() { s.Close(); base = old })
	a := config()
	a.Auto = true
	a.Drive = true
	a.Kinds = []string{"rlog"}
	a.Loop = false
	a.Rate = 2
	a.TransferRate = 10
	a.FixedTransfer = false
	mustTrip(t, apply(a))
	return c, a
}
func (s *testCatalog) count(key string) int {
	s.Lock()
	defer s.Unlock()
	return s.requests["GET/dashcam/download/"+key]
}
func reboot(t *testing.T) {
	t.Helper()
	var a Settings
	mustTrip(t, loadJSON("settings.json", &a))
	cachePlan = cacheState{}
	hist = History{}
	hasNewAnalysis.Store(false)
	mustTrip(t, apply(a))
}
func TestPowerLossPreviousRouteAndPagination(t *testing.T) {
	c, a := catalogFixture(t)
	ctx := context.Background()
	c.routes = []string{"tripA--1,tripA--0", "unrelated--0"}
	for _, seg := range []string{"tripA--0", "tripA--1", "tripA--2", "tripB--0", "tripC--0", "unrelated--0"} {
		c.files[seg+"/rlog"] = bytes.Repeat([]byte(seg), 500)
	}
	c.fail = "tripA--1/rlog"
	if automatic(ctx) == nil {
		t.Fatal("expected interrupted GET")
	}
	name := filepath.Join(a.Path, "tripA--1")
	if !regular(filepath.Join(name, receiving)) || regular(filepath.Join(name, "rlog.zst")) {
		t.Fatal("unfinished segment incorrectly committed")
	}
	var plan backupPlan
	mustTrip(t, loadJSON(planFile(a), &plan))
	if plan.Last != "tripA" || len(plan.Routes) != 1 {
		t.Fatal(plan)
	}
	mustTrip(t, os.WriteFile(filepath.Join(name, ".partial-"+a.ID+"-rlog"), []byte("old half"), 0600))
	c.routes = []string{"tripC--0", "tripB--0", "tripA--2,tripA--1,tripA--0", "unrelated--0"}
	c.fail = ""
	reboot(t)
	mustTrip(t, automatic(ctx))
	for key, body := range c.files {
		seg, _, _ := strings.Cut(key, "/")
		want := 1
		if seg == "unrelated--0" {
			want = 0
		} else if seg == "tripA--1" {
			want = 2
		}
		if c.count(key) != want {
			t.Fatal(key, c.count(key), want)
		}
		if want > 0 {
			b, e := os.ReadFile(filepath.Join(a.Path, seg, "rlog.zst"))
			mustTrip(t, e)
			if !bytes.Equal(b, body) || regular(filepath.Join(a.Path, seg, receiving)) {
				t.Fatal(seg)
			}
		}
	}
	if screen().Recovery.Pending != 0 || !hasNewAnalysis.Load() {
		t.Fatal(screen())
	}
	reboot(t)
	mustTrip(t, automatic(ctx))
	if c.count("tripA--1/rlog") != 2 {
		t.Fatal("duplicate")
	}
}
func TestReconcileMissingTruncatedAndRotated(t *testing.T) {
	c, a := catalogFixture(t)
	ctx := context.Background()
	c.routes = []string{"z--2,z--1,z--0"}
	for i := 0; i < 3; i++ {
		c.files[fmt.Sprintf("z--%d/rlog", i)] = []byte("original content")
	}
	mustTrip(t, automatic(ctx))
	mustTrip(t, os.Remove(filepath.Join(a.Path, "z--0", "rlog.zst")))
	mustTrip(t, os.Truncate(filepath.Join(a.Path, "z--1", "rlog.zst"), 3))
	mustTrip(t, os.Remove(filepath.Join(a.Path, "z--2", "rlog.zst")))
	delete(hist.Files, "z--2/rlog")
	hist.Retired["z--2"] = true
	mustTrip(t, record())
	reboot(t)
	mustTrip(t, automatic(ctx))
	if c.count("z--0/rlog") != 2 || c.count("z--1/rlog") != 2 || c.count("z--2/rlog") != 1 {
		t.Fatal("reconciliation")
	}
	files, _ := filepath.Glob(filepath.Join(a.Path, "z--1", "*.incomplete-*"))
	if len(files) != 1 {
		t.Fatal("original damaged copy not kept")
	}
	if usage() != 32 {
		t.Fatal(usage())
	}
}
func TestTransferGates(t *testing.T) {
	c, a := catalogFixture(t)
	c.moving = true
	c.routes = []string{"r--0"}
	c.files["r--0/rlog"] = make([]byte, 11_000_000)
	var saw atomic.Bool
	go func() {
		for i := 0; i < 300; i++ {
			if c.count("r--0/rlog") > 0 {
				c.Lock()
				c.ready = false
				c.Unlock()
				saw.Store(true)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if e := automatic(context.Background()); e == nil || !saw.Load() || regular(filepath.Join(a.Path, "r--0", "rlog.zst")) {
		t.Fatal("health loss did not stop transfer", e)
	}
	c.Lock()
	c.ready = true
	c.usb = false
	c.files["r--0/rlog"] = make([]byte, 1_000_000)
	c.Unlock()
	start := time.Now()
	mustTrip(t, automatic(context.Background()))
	if time.Since(start) < 480*time.Millisecond || screen().Speed.Limit != 2 || screen().Speed.Mode != "JetLink" {
		t.Fatal(time.Since(start), screen())
	}
}
func TestRecoveryBeforeAnalysis(t *testing.T) {
	if os.Getenv("C4_SAMPLE") == "" {
		t.Skip()
	}
	c, a := catalogFixture(t)
	ctx := context.Background()
	c.routes = []string{"d--0"}
	c.files["d--0/rlog"], _ = os.ReadFile(os.Getenv("C4_SAMPLE"))
	c.fail = "d--0/rlog"
	if automatic(ctx) == nil {
		t.Fatal("missed interruption")
	}
	p := filepath.Join(a.Path, "d--0")
	if !regular(filepath.Join(p, receiving)) {
		t.Fatal("no marker")
	}
	// A valid rlog beside an interrupted camera must still be held.
	mustTrip(t, os.WriteFile(filepath.Join(p, "rlog.zst"), c.files["d--0/rlog"], 0600))
	before := info().Count
	mustTrip(t, analyzeBatch(ctx, nil, true))
	if info().Count != before {
		t.Fatal("analyzed pending transfer")
	}
	mustTrip(t, os.Remove(filepath.Join(p, "rlog.zst")))
	c.fail = ""
	reboot(t)
	mustTrip(t, automatic(ctx))
	engineDir, _ = filepath.Abs("engine")
	py = os.Getenv("C4_PY")
	mustTrip(t, analyzeBatch(ctx, nil, true))
	if info().Count != before+1 || !outputs(filepath.Join(a.Path, "C4-Analysis", "d--0")) {
		t.Fatal("analysis not resumed", info())
	}
	mustTrip(t, analyzeBatch(ctx, nil, true))
	if info().Count != before+1 {
		t.Fatal("repeated analysis")
	}
}
func TestOldVaultRecovery(t *testing.T) {
	c, a := catalogFixture(t)
	ctx := context.Background()
	c.routes = []string{"new--0", "old--1,old--0", "unrelated--0"}
	c.files["new--0/rlog"] = []byte("current")
	c.files["old--0/rlog"] = []byte("done")
	c.files["old--1/rlog"] = []byte("missed")
	rememberRoute(a.Path, []string{"old--0", "old--1"}, 1700500000)
	_, e := transfer(ctx, Item{"old--0", "rlog"})
	mustTrip(t, e)
	reboot(t)
	mustTrip(t, automatic(ctx))
	if c.count("old--0/rlog") != 1 || c.count("old--1/rlog") != 1 || c.count("new--0/rlog") != 1 || len(cachePlan.plan.Routes) != 2 {
		t.Fatal(cachePlan.plan)
	}
}
func TestMissingSegmentAndRolledOffRoute(t *testing.T) {
	c, a := catalogFixture(t)
	c.routes = []string{"trip--2,trip--0"}
	c.files["trip--2/rlog"] = []byte("done")
	c.files["trip--0/rlog"] = []byte("incomplete")
	c.fail = "trip--0/rlog"
	if automatic(context.Background()) == nil {
		t.Fatal("expected transfer interruption")
	}
	c.fail = ""
	c.routes = []string{"trip--2"}
	reboot(t)
	mustTrip(t, automatic(context.Background()))
	if screen().Recovery.Lost != 1 {
		t.Fatal(screen().Recovery)
	}
	c.routes = []string{"other--0"}
	c.files["other--0/rlog"] = []byte("new")
	reboot(t)
	mustTrip(t, automatic(context.Background()))
	if screen().Recovery.Lost != 1 {
		t.Fatal("forgot missing segment after route removed")
	}
	c.routes = []string{"other--0", "trip--2,trip--0"}
	reboot(t)
	mustTrip(t, automatic(context.Background()))
	if screen().Recovery.Lost != 0 || !regular(filepath.Join(a.Path, "trip--0", "rlog.zst")) {
		t.Fatal("did not recover")
	}
}
func TestCrashAtLastRename(t *testing.T) {
	c, a := catalogFixture(t)
	c.routes = []string{"x--0"}
	c.files["x--0/rlog"] = []byte("done")
	mustTrip(t, automatic(context.Background()))
	// No more files needed but the system lost power before clearing this marker.
	mustTrip(t, beginReceiving(a, "x--0"))
	reboot(t)
	mustTrip(t, automatic(context.Background()))
	if c.count("x--0/rlog") != 1 || regular(filepath.Join(a.Path, "x--0", receiving)) {
		t.Fatal("pending flag left after reboot")
	}
}
func TestRepeatedPageRejected(t *testing.T) {
	tripFolder(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"hasMore":true,"nextOffset":0,"routes":[{"route":"a","segmentFolders":["a--0"]}]}`)
	}))
	defer s.Close()
	old := base
	defer func() { base = old }()
	base = s.URL + "/"
	if _, e := indexRoutes(context.Background(), 0, 40, 1); e == nil {
		t.Fatal("non-advancing page accepted")
	}
}
