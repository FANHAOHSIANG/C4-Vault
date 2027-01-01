package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustTrip(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func tripFolder(t *testing.T) string {
	t.Helper()
	homeDir = t.TempDir()
	a, err := folder(t.TempDir())
	mustTrip(t, err)
	mustTrip(t, apply(a))
	return a.Path
}

type blanks struct{}

func (blanks) Read(b []byte) (int, error) { clear(b); return len(b), nil }
func sampleSegment(t *testing.T, dir, seg string, n int64, end bool) {
	t.Helper()
	path := segmentPath(dir, seg)
	folder := filepath.Dir(path)
	mustTrip(t, os.MkdirAll(folder, 0700))
	meta, _ := json.Marshal(segmentInfo{Start: 1798761600, End: end, Clips: 1, Events: 3})
	f, e := os.Create(path)
	mustTrip(t, e)
	w := zip.NewWriter(f)
	for name, buf := range map[string][]byte{"Report.html": []byte("report " + seg), "TripSegment.json": meta, "events.csv": []byte("t,event\n1,example\n")} {
		h, e := w.Create(name)
		mustTrip(t, e)
		_, e = h.Write(buf)
		mustTrip(t, e)
		mustTrip(t, os.WriteFile(filepath.Join(folder, name), buf, 0600))
	}
	c, e := w.CreateHeader(&zip.FileHeader{Name: "clip-01-1.0s.mp4", Method: zip.Store})
	mustTrip(t, e)
	_, e = io.CopyN(c, blanks{}, n)
	mustTrip(t, e)
	mustTrip(t, w.Close())
	mustTrip(t, f.Close())
	mustTrip(t, markDone(folder, "1.5|false|0|rlog.zst-1-12345;"))
}
func tripPass(t *testing.T, dir string, now bool, want int) {
	t.Helper()
	n, e := mergeTrips(context.Background(), dir, false, now)
	mustTrip(t, e)
	if n != want {
		t.Fatalf("expected %d, merged %d", want, n)
	}
}
func checkedTrip(t *testing.T, dir, id string, count, parts int) tripManifest {
	t.Helper()
	m, ok := published(dir, id)
	if !ok || m.Count != count || len(m.Parts) != parts {
		t.Fatalf("bad trip %s %#v", id, m)
	}
	total := 0
	for _, p := range m.Parts {
		path, ok := tripDownload(dir, id, m.Version, p.Name, true)
		if !ok {
			t.Fatal("missing download")
		}
		z, e := zip.OpenReader(path)
		mustTrip(t, e)
		reports := 0
		for _, f := range z.File {
			if f.Name != "index.html" && f.Name != "Report.html" && !strings.HasPrefix(f.Name, id+"--") && !reportAsset.MatchString(f.Name) {
				t.Fatal(f.Name)
			}
			if strings.HasSuffix(f.Name, "Report.html") {
				reports++
			}
			if strings.Contains(f.Name, "Replay") || strings.Contains(f.Name, "rlog") {
				t.Fatal("raw data included")
			}
			r, e := f.Open()
			mustTrip(t, e)
			if f.Name == "index.html" {
				b, e := io.ReadAll(r)
				mustTrip(t, e)
				if strings.Count(string(b), "/Report.html") != p.Count {
					t.Fatal("index count")
				}
			} else {
				_, e = io.Copy(io.Discard, r)
				mustTrip(t, e)
			}
			mustTrip(t, r.Close())
		}
		mustTrip(t, z.Close())
		if reports != p.Count {
			t.Fatal("missing reports")
		}
		total += reports
	}
	if total != count {
		t.Fatal(total)
	}
	return m
}
func TestTripCompletion(t *testing.T) {
	dir := tripFolder(t)
	r := "00000002--2222222222"
	sampleSegment(t, dir, r+"--0", 10, false)
	sampleSegment(t, dir, r+"--2", 12, true)
	sampleSegment(t, dir, "day--0", 300, true)
	tripPass(t, dir, false, 1)
	other := checkedTrip(t, dir, "day", 1, 1)
	if _, ok := published(dir, r); ok {
		t.Fatal("premature")
	}
	past := time.Now().Add(-tripQuiet - time.Minute)
	for _, i := range []string{"0", "2"} {
		mustTrip(t, os.Chtimes(segmentPath(dir, r+"--"+i), past, past))
	}
	tripPass(t, dir, false, 1)
	old := checkedTrip(t, dir, r, 2, 1)
	if old.Closed || old.Missing != 1 || old.Parts[0].Name != "C4-"+r+".zip" {
		t.Fatal(old)
	}
	tripPass(t, dir, false, 0)
	sampleSegment(t, dir, r+"--1", 11, false)
	tripPass(t, dir, false, 1)
	m := checkedTrip(t, dir, r, 3, 1)
	if !m.Closed || m.Missing != 0 || m.Version == old.Version {
		t.Fatal(m)
	}
	if _, ok := tripDownload(dir, r, old.Version, old.Parts[0].Name, false); ok || safeDir(filepath.Join(tripRoot(dir, r), old.Version)) {
		t.Fatal("old download still live")
	}
	if x, _ := published(dir, "day"); x.Version != other.Version {
		t.Fatal("different trip changed")
	}
	rememberRoute(dir, []string{r + "--0", r + "--3"}, 1798761530)
	tripPass(t, dir, true, 1)
	x := checkedTrip(t, dir, r, 3, 1)
	if x.Start != 1798761530 || x.Closed || x.Missing != 1 {
		t.Fatal(x)
	}
}
func TestTripPending(t *testing.T) {
	dir := tripFolder(t)
	sampleSegment(t, dir, "car--0", 5, true)
	raw := filepath.Join(dir, "car--1")
	mustTrip(t, os.Mkdir(raw, 0700))
	mustTrip(t, os.WriteFile(filepath.Join(raw, "rlog.zst"), []byte("data"), 0600))
	tripPass(t, dir, true, 0)
	l := listTrips(dir, false)
	if len(l) != 1 || l[0].Pending != 1 || l[0].Pack != nil {
		t.Fatal(l)
	}
	sampleSegment(t, dir, "car--1", 7, true)
	tripPass(t, dir, true, 0)
	target := filepath.Dir(segmentPath(dir, "car--1"))
	mustTrip(t, markDone(target, "1.5|false|3|"+sources(raw, false)))
	f := filepath.Join(raw, ".partial-test")
	mustTrip(t, os.WriteFile(f, []byte("..."), 0600))
	tripPass(t, dir, true, 0)
	mustTrip(t, os.Remove(f))
	tripPass(t, dir, false, 1)
	checkedTrip(t, dir, "car", 2, 1)
	mustTrip(t, os.WriteFile(filepath.Join(raw, "ecamera.hevc"), []byte("new"), 0600))
	if listTrips(dir, false)[0].Pack != nil {
		t.Fatal("stale ZIP offered")
	}
	mustTrip(t, markDone(target, "1.5|true|0|"+sources(raw, true)))
	tripPass(t, dir, true, 0)
	n, e := mergeTrips(context.Background(), dir, true, true)
	mustTrip(t, e)
	if n != 1 {
		t.Fatal(n)
	}
	m := checkedTrip(t, dir, "car", 2, 1)
	if _, ok := tripDownload(dir, m.Route, m.Version, m.Parts[0].Name, false); ok {
		t.Fatal("DM privacy setting ignored")
	}
}
func TestTripPlan(t *testing.T) {
	dir := tripFolder(t)
	for _, j := range []int{10, 2, 1} {
		sampleSegment(t, dir, fmt.Sprintf("a--%d", j), 10000, false)
	}
	gs, e := tripScan(dir, false)
	mustTrip(t, e)
	g := gs["a"]
	if g.Sources[0].Number != 1 || g.Sources[1].Number != 2 || g.Sources[2].Number != 10 {
		t.Fatal("segment order")
	}
	m := g.manifest()
	ps, e := planTrip(dir, g, m, tripLimit)
	mustTrip(t, e)
	if len(ps) != 1 {
		t.Fatal("split unnecessarily")
	}
	cap := ps[0].Bytes
	for _, d := range []int64{0, -1} {
		p, e := planTrip(dir, g, m, cap+d)
		mustTrip(t, e)
		if len(p) != 1-int(d) {
			t.Fatal("incorrect boundary")
		}
	}
	mustTrip(t, publishTrip(context.Background(), dir, g, false, cap-1))
	m = checkedTrip(t, dir, "a", 3, 2)
	if m.Parts[0].Last != 2 || m.Parts[1].First != 10 || m.Parts[0].Name != "C4-a-001-of-002.zip" || m.Parts[1].Name != "C4-a-002-of-002.zip" {
		t.Fatal(m)
	}
	sampleSegment(t, dir, "b--0", 10000, true)
	gs, e = tripScan(dir, false)
	mustTrip(t, e)
	g = gs["b"]
	st, e := os.Stat(segmentPath(dir, "b--0"))
	mustTrip(t, e)
	mustTrip(t, publishTrip(context.Background(), dir, g, false, st.Size()))
	solo := checkedTrip(t, dir, "b", 1, 1)
	if solo.Parts[0].Bytes != st.Size() {
		t.Fatal("near-limit ZIP changed")
	}
}
func TestTripFailedReplacement(t *testing.T) {
	dir := tripFolder(t)
	sampleSegment(t, dir, "a--0", 32, true)
	tripPass(t, dir, true, 1)
	before := checkedTrip(t, dir, "a", 1, 1)
	sampleSegment(t, dir, "a--1", 4096, true)
	groups, e := tripScan(dir, false)
	mustTrip(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if publishTrip(ctx, dir, groups["a"], false, tripLimit) == nil {
		t.Fatal("ignored cancellation")
	}
	zpath := segmentPath(dir, "a--1")
	b, e := os.ReadFile(zpath)
	mustTrip(t, e)
	i := bytes.Index(b, make([]byte, 1024))
	if i < 0 {
		t.Fatal("missing test data")
	}
	b[i] = 1
	mustTrip(t, os.WriteFile(zpath, b, 0600))
	if _, e := mergeTrips(context.Background(), dir, false, true); e == nil {
		t.Fatal("corrupt content accepted")
	}
	after := checkedTrip(t, dir, "a", 1, 1)
	if before.Version != after.Version {
		t.Fatal("lost known good")
	}
	files, e := os.ReadDir(tripRoot(dir, "a"))
	mustTrip(t, e)
	if len(files) != 2 {
		t.Fatalf("partial data left %v", files)
	}
	f, e := os.Create(zpath)
	mustTrip(t, e)
	w := zip.NewWriter(f)
	for _, name := range []string{"Report.html", "../outside.csv"} {
		p, e := w.Create(name)
		mustTrip(t, e)
		_, e = io.WriteString(p, "no")
		mustTrip(t, e)
	}
	mustTrip(t, w.Close())
	mustTrip(t, f.Close())
	if _, e := mergeTrips(context.Background(), dir, false, true); e == nil {
		t.Fatal("unsafe member")
	}
}
func TestTripDownload(t *testing.T) {
	dir := tripFolder(t)
	sampleSegment(t, dir, "a--0", 4000, true)
	tripPass(t, dir, true, 1)
	m := checkedTrip(t, dir, "a", 1, 1)
	host := "192.168.1.5:8746"
	handler := mobileHandler(host, "0123456789")
	var cookie *http.Cookie
	req := func(method, path, body string, code int, partial bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		if partial {
			r.Header.Set("Range", "bytes=0-3")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %d", path, w.Code)
		}
		return w
	}
	url := "/trip/" + config().ID + "/a/" + m.Version + "/" + m.Parts[0].Name
	req("GET", url, "", 403, false)
	cookie = req("POST", "/pair", "0123456789", 204, false).Result().Cookies()[0]
	st := req("POST", "/status", "", 200, false)
	var res struct{ Trips []tripListing }
	mustTrip(t, json.Unmarshal(st.Body.Bytes(), &res))
	if len(res.Trips) != 1 || res.Trips[0].Pack == nil {
		t.Fatal("missing phone download")
	}
	w := req("GET", url, "", 200, false)
	if !strings.Contains(w.Header().Get("Content-Disposition"), m.Parts[0].Name) || int64(w.Body.Len()) != m.Parts[0].Bytes {
		t.Fatal("bad response")
	}
	w = req("GET", url, "", 206, true)
	if w.Body.String() != "PK\x03\x04" {
		t.Fatal("range")
	}
	for _, p := range []string{url + "x", strings.Replace(url, m.Version, "set-0", 1), strings.Replace(url, config().ID, "wrong", 1), strings.Replace(url, m.Parts[0].Name, "current.json", 1)} {
		req("GET", p, "", 404, false)
	}
	sampleSegment(t, dir, "a--1", 20, false)
	req("POST", "/merge", config().ID, 200, false)
	for i := 0; i < 500 && info().Busy; i++ {
		time.Sleep(time.Millisecond * 10)
	}
	checkedTrip(t, dir, "a", 2, 1)
	req("GET", url, "", 404, false)
}
func TestTripLegacy(t *testing.T) {
	p := os.Getenv("C4_LEGACY_ZIP")
	if p == "" {
		t.Skip()
	}
	dir := tripFolder(t)
	seg := "00000001--1111111111--2"
	target := filepath.Dir(segmentPath(dir, seg))
	sampleSegment(t, dir, seg, 10, false)
	mustTrip(t, os.Remove(filepath.Join(target, "TripSegment.json")))
	b, e := os.ReadFile(p)
	mustTrip(t, e)
	mustTrip(t, os.WriteFile(segmentPath(dir, seg), b, 0600))
	tripPass(t, dir, true, 1)
	m := checkedTrip(t, dir, "00000001--1111111111", 1, 1)
	if m.Closed || m.Missing != 2 {
		t.Fatal(m)
	}
	file, _ := tripDownload(dir, m.Route, m.Version, m.Parts[0].Name, false)
	z, e := zip.OpenReader(file)
	mustTrip(t, e)
	defer z.Close()
	found := false
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, ".mp4") {
			found = true
		}
	}
	if !found {
		t.Fatal("legacy video lost")
	}
	t.Log("legacy ZIP with clip", m.Parts)
}
func TestTrip450MB(t *testing.T) {
	if os.Getenv("C4_LARGE") == "" {
		t.Skip()
	}
	dir := tripFolder(t)
	for j, n := range []int64{222_000_000, 227_950_000, 1_000_000} {
		sampleSegment(t, dir, fmt.Sprintf("big--%d", j), n, j == 2)
	}
	tripPass(t, dir, false, 1)
	m := checkedTrip(t, dir, "big", 3, 2)
	if m.Parts[0].Bytes > 450000000 || m.Parts[0].Bytes < 449950000 || m.Parts[0].Count != 2 || m.Parts[1].Count != 1 {
		t.Fatal(m)
	}
	t.Log("size verification", m.Parts)
}
