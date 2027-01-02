package main

// Shared by the Mac and Windows builds. A trip is the full C4 route ID.
// Scan committed analysis results, not the list processed in this invocation.
import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const receiving = ".c4vault-receiving"
const tripLimit int64 = 450_000_000
const tripQuiet = 2 * time.Minute

var routeID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,99}$")
var generationID = regexp.MustCompile("^set-[0-9]+$")
var reportAsset = regexp.MustCompile(`^(Report\.html|TripSegment\.json|[A-Za-z0-9_-]+\.csv|(?:vsm|clip)-[0-9]{2}-[0-9]+\.[0-9]s\.mp4)$`)

func splitSegment(s string) (string, int, bool) {
	i := strings.LastIndex(s, "--")
	if i <= 0 || !valid.MatchString(s) || !routeID.MatchString(s[:i]) {
		return "", 0, false
	}
	n, err := strconv.ParseUint(s[i+2:], 10, 31)
	return s[:i], int(n), err == nil
}

type segmentInfo struct {
	Start         int64
	End           bool
	Events, Clips int
	VSM           bool `json:",omitempty"`
	VSMEvents     int  `json:",omitempty"`
	VSMClips      int  `json:",omitempty"`
}
type segmentInput struct {
	Name   string
	Number int
	Meta   segmentInfo
	DM     bool
	Key    string
}
type routeHints struct {
	Start int64
	Last  int
}
type tripPart struct {
	Name               string
	Bytes              int64
	First, Last, Count int
}
type tripManifest struct {
	Route, Version, Signature   string
	Start, PackTime             int64
	Count, First, Last, Missing int
	Closed, DM                  bool
	VSM                         bool
	VSMProfile                  string `json:",omitempty"`
	VSMEvents, VSMClips         int
	Parts                       []tripPart
}
type routeWork struct {
	VSMProfile         string
	Route              string
	Sources            []segmentInput
	Start, Changed     int64
	LastKnown, Pending int
	Live               bool
}
type tripListing struct {
	Route          string
	Count, Pending int
	Time           int64
	Summary        string
	Pack           *tripManifest
}

func tripBase(dir string) string        { return filepath.Join(dir, "C4-Analysis") }
func tripRoot(dir, route string) string { return filepath.Join(tripBase(dir), "Trips", route) }
func strictDir(dir string) error {
	if e := os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	if !safeDir(dir) {
		return fmt.Errorf("無效的行程資料夾")
	}
	return nil
}
func tinyJSON(name string, x any) bool {
	st, e := os.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return false
	}
	b, e := os.ReadFile(name)
	return e == nil && json.Unmarshal(b, x) == nil
}
func atomicTripJSON(dir, file string, x any) error {
	f, e := os.CreateTemp(dir, ".writing-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(x)
	if e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(dir, file))
}

// The C4 API excludes the currently writing tail. Persist the highest *known*
// index without treating that value as proof the route has ended.
func rememberRoute(dir string, names []string, start int64) {
	if len(names) == 0 {
		return
	}
	r, _, ok := splitSegment(names[0])
	if !ok {
		return
	}
	top := 0
	for _, s := range names {
		rr, i, ok := splitSegment(s)
		if !ok || r != rr {
			return
		}
		top = max(top, i)
	}
	a := tripBase(dir)
	h := filepath.Join(a, "TripInputs")
	if strictDir(a) != nil || strictDir(h) != nil {
		return
	}
	var old routeHints
	found := tinyJSON(filepath.Join(h, r+".json"), &old)
	if old.Start > 0 {
		start = old.Start
	}
	next := routeHints{start, max(top, old.Last)}
	if !found || old != next {
		_ = atomicTripJSON(h, r+".json", next)
	}
}

func segmentPath(dir, seg string) string { return filepath.Join(tripBase(dir), seg, "C4-Share.zip") }
func tripScan(dir string, dm bool, only ...string) (map[string]*routeWork, error) {
	root := tripBase(dir)
	groups := map[string]*routeWork{}
	useVSM := vsmPrefs()
	schema := profile(dir, useVSM)
	if !safeDir(root) {
		return groups, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, ls := range [][]os.DirEntry{entries, raw} {
		for _, d := range ls {
			if d.IsDir() && valid.MatchString(d.Name()) {
				names[d.Name()] = true
			}
		}
	}
	for name := range names {
		route, n, ok := splitSegment(name)
		if !ok || len(only) > 0 && route != only[0] {
			continue
		}
		target := filepath.Join(root, name)
		source := filepath.Join(dir, name)
		var sig string
		live := false
		if safeDir(source) {
			sig = sources(source, dm || useVSM)
			live = regular(filepath.Join(source, receiving))
			if ls, e := os.ReadDir(source); e == nil {
				for _, f := range ls {
					if strings.HasPrefix(f.Name(), ".partial-") {
						if st, e := f.Info(); e == nil && time.Since(st.ModTime()) < tripQuiet {
							live = true
							break
						}
					}
				}
			}
		}
		exists := safeDir(target)
		if sig == "" && !exists && !live {
			continue
		}
		g := groups[route]
		if g == nil {
			g = &routeWork{Route: route, VSMProfile: schema}
			groups[route] = g
			var h routeHints
			hp := filepath.Join(root, "TripInputs")
			if safeDir(hp) && tinyJSON(filepath.Join(hp, route+".json"), &h) && h.Last >= 0 && h.Last < 1<<31 {
				g.Start = h.Start
				g.LastKnown = h.Last
			}
		}
		g.LastKnown = max(g.LastKnown, n)
		g.Live = g.Live || live
		if sig != "" || live {
			if st, e := os.Lstat(source); e == nil {
				g.Changed = max(g.Changed, st.ModTime().Unix())
			}
		}
		if !exists {
			g.Pending++
			continue
		}
		stamp := filepath.Join(target, "finished.txt")
		st, e := os.Lstat(stamp)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
			if sig != "" {
				g.Pending++
			}
			continue
		}
		b, e := os.ReadFile(stamp)
		bits := strings.SplitN(string(b), "|", 4)
		if e != nil || len(bits) != 4 || schema == "" || (bits[0] != schema && (sig != "" || bits[0] != "1.5")) || (bits[1] != "false" && bits[1] != "true") || (!dm && bits[1] == "true") {
			g.Pending++
			continue
		}
		if sig != "" && !sameInputs(string(b), fmt.Sprintf("%s|%t|0|%s", schema, dm, sig)) {
			g.Pending++
			continue
		}
		z, e := os.Lstat(segmentPath(dir, name))
		if e != nil || !z.Mode().IsRegular() || z.Size() <= 0 || z.Size() > tripLimit || !regular(filepath.Join(target, "Report.html")) {
			if sig != "" {
				g.Pending++
			}
			continue
		}
		var meta segmentInfo
		if !tinyJSON(filepath.Join(target, "TripSegment.json"), &meta) && strings.HasPrefix(bits[0], "1.11-vsm:") {
			// Missing optional metadata must not disable access checks on an existing side-window package.
			meta.VSM = true
		}
		g.Sources = append(g.Sources, segmentInput{name, n, meta, bits[1] == "true", fmt.Sprintf("%x:%d:%d:%d", sha256.Sum256(b), z.Size(), z.ModTime().UnixMilli(), st.ModTime().UnixMilli())})
		g.Changed = max(g.Changed, z.ModTime().Unix())
	}
	for route, g := range groups {
		if len(g.Sources) == 0 && g.Pending == 0 && !g.Live {
			delete(groups, route)
			continue
		}
		sort.Slice(g.Sources, func(i, j int) bool {
			a, b := g.Sources[i], g.Sources[j]
			if a.Number == b.Number {
				return a.Name < b.Name
			}
			return a.Number < b.Number
		})
	}
	return groups, nil
}

func (g *routeWork) manifest() tripManifest {
	m := tripManifest{Route: g.Route, Count: len(g.Sources), Start: g.Start}
	if m.Count == 0 {
		return m
	}
	m.First = g.Sources[0].Number
	end := g.Sources[m.Count-1]
	m.Last = end.Number
	if m.Start == 0 {
		m.Start = g.Sources[0].Meta.Start
	}
	unique, prior := 0, -1
	for _, s := range g.Sources {
		if s.Number != prior {
			unique++
		}
		prior = s.Number
		m.DM = m.DM || s.DM
		m.VSM = m.VSM || s.Meta.VSM
		m.VSMEvents += s.Meta.VSMEvents
		m.VSMClips += s.Meta.VSMClips
	}
	if m.VSM {
		m.VSMProfile = g.VSMProfile
	}
	m.Missing = max(m.Last, g.LastKnown) + 1 - unique
	m.Closed = end.Meta.End && m.Missing == 0 && unique == m.Count && g.Pending == 0
	b, _ := json.Marshal([]any{"vault-trip-v1", g.Route, g.LastKnown, g.Start, g.Sources})
	m.Signature = fmt.Sprintf("%x", sha256.Sum256(b))
	return m
}

func partName(route string, i, total int) string {
	if total == 1 {
		return "C4-" + route + ".zip"
	}
	return fmt.Sprintf("C4-%s-%03d-of-%03d.zip", route, i, total)
}
func published(dir, route string) (tripManifest, bool) {
	var m tripManifest
	if !routeID.MatchString(route) || !safeDir(tripBase(dir)) || !safeDir(filepath.Join(tripBase(dir), "Trips")) || !safeDir(tripRoot(dir, route)) {
		return m, false
	}
	d := tripRoot(dir, route)
	if !tinyJSON(filepath.Join(d, "current.json"), &m) || m.Route != route || len(m.Parts) == 0 || !generationID.MatchString(m.Version) {
		return m, false
	}
	path := filepath.Join(d, m.Version)
	if !safeDir(path) {
		return m, false
	}
	for i, p := range m.Parts {
		if p.Name != partName(route, i+1, len(m.Parts)) || p.Bytes <= 0 || p.Bytes > tripLimit {
			return m, false
		}
		st, e := os.Lstat(filepath.Join(path, p.Name))
		if e != nil || !st.Mode().IsRegular() || st.Size() != p.Bytes {
			return m, false
		}
	}
	return m, true
}

// Desktop and paired phone consume the same, fully published generation.
// Never serve arbitrary filenames supplied in URLs or copied disk metadata.
func tripDownload(dir, route, version, name string, dm bool) (string, bool) {
	m, ok := published(dir, route)
	if !ok || m.Version != version || m.DM && !dm || m.VSM && (!vsmPrefs() || m.VSMProfile == "" || m.VSMProfile != profile(dir, true)) {
		return "", false
	}
	for _, p := range m.Parts {
		if p.Name == name {
			return filepath.Join(tripRoot(dir, route), version, p.Name), true
		}
	}
	return "", false
}

func scope(m tripManifest) string {
	if m.Closed {
		return "行程已結束"
	}
	if m.Missing > 0 {
		return fmt.Sprintf("已備份範圍，缺 %d 段", m.Missing)
	}
	return "已備份範圍，未確認最後一段"
}
func listTrips(dir string, dm bool) []tripListing {
	groups, _ := tripScan(dir, dm)
	items := []tripListing{}
	for _, g := range groups {
		m := g.manifest()
		item := tripListing{Route: g.Route, Count: m.Count, Time: g.Changed, Pending: g.Pending}
		prev, ok := published(dir, g.Route)
		switch {
		case g.Live:
			item.Summary = "下載中"
		case g.Pending > 0:
			item.Summary = fmt.Sprintf("等待 %d 段分析或檢查 DM 設定", g.Pending)
		case ok && prev.Signature == m.Signature && (!prev.DM || dm):
			item.Pack = &prev
			item.Summary = scope(prev)
			item.Time = prev.PackTime
		default:
			item.Summary = "等待合併"
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Time == items[j].Time {
			return items[i].Route > items[j].Route
		}
		return items[i].Time > items[j].Time
	})
	return items
}

// Store already-compressed files with fresh headers. Exact per-record cost for
// regular ZIP32 members without extras, file comments or data descriptors.
const directoryEnd int64 = 22

func recordCost(name string, compressed int64) int64 {
	return 30 + 46 + int64(2*len(name)) + compressed
}

type tripUnit struct {
	Src     segmentInput
	Cost    int64
	Files   int
	Row     string
	ZipSize int64
}
type tripPlan struct {
	Units []tripUnit
	Solo  bool
	Bytes int64
}

func inspectUnit(dir string, s segmentInput) (tripUnit, error) {
	u := tripUnit{Src: s}
	path := segmentPath(dir, s.Name)
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > tripLimit {
		return u, fmt.Errorf("找不到分析包 %s", s.Name)
	}
	u.ZipSize = st.Size()
	z, e := zip.OpenReader(path)
	if e != nil {
		return u, e
	}
	defer z.Close()
	seen := map[string]bool{}
	clips := 0
	for _, f := range z.File {
		if !reportAsset.MatchString(f.Name) || !f.Mode().IsRegular() || f.Flags&1 != 0 || (f.Method != zip.Store && f.Method != zip.Deflate) || f.UncompressedSize64 > uint64(tripLimit) || f.CompressedSize64 > uint64(tripLimit) || seen[strings.ToLower(f.Name)] {
			return u, fmt.Errorf("%s 含非分析檔或異常檔名", s.Name)
		}
		seen[strings.ToLower(f.Name)] = true
		if strings.HasSuffix(f.Name, ".mp4") {
			clips++
		}
		u.Cost += recordCost(s.Name+"/"+f.Name, int64(f.CompressedSize64))
		u.Files++
	}
	if !seen["report.html"] || u.Files > 256 {
		return u, fmt.Errorf("片段 %s 缺報告或檔案過多", s.Name)
	}
	ev := "—"
	if seen["tripsegment.json"] {
		ev = strconv.Itoa(s.Meta.Events)
	}
	vs := "—"
	if s.Meta.VSM {
		vs = fmt.Sprintf("%d 件 / %d 片", s.Meta.VSMEvents, s.Meta.VSMClips)
	}
	u.Row = fmt.Sprintf("<tr><td>#%d</td><td>%s</td><td>%d</td><td>%s</td><td><a href=\"%s/Report.html\">開啟報告</a></td></tr>\n", s.Number, ev, clips, vs, s.Name)
	return u, nil
}
func indexHead(m tripManifest, num, total int) string {
	return fmt.Sprintf(`<!doctype html><html lang="zh-Hant"><meta charset=utf-8><meta name="viewport" content="width=device-width,initial-scale=1"><title>C4 Vault · %s</title><style>body{margin:5%% auto;padding:0 16px;max-width:760px;color:#153546;font:16px/1.6 system-ui}table{width:100%%;text-align:left}td,th{border-bottom:1px solid #d6e2e6;padding:.6em .2em}a,b{color:#007668}p{overflow-wrap:anywhere}</style><b>C4 VAULT　/　%04d of %04d</b><h2>行程分析索引</h2><p>%s　·　%s　·　共 %d 段</p><p>本包可單獨解壓。事件數為待覆核的候選，舊版未記錄時顯示 —。</p><table><tr><th>片段</th><th>事件</th><th>短片</th><th>VSM</th><th>分析</th></tr>`, html.EscapeString(m.Route), num, total, html.EscapeString(m.Route), scope(m), m.Count)
}

const indexEnd = "</table></html>"

func planTrip(dir string, g *routeWork, m tripManifest, limit int64) ([]tripPlan, error) {
	base := directoryEnd + recordCost("index.html", int64(len(indexHead(m, 1, 1)+indexEnd)))
	var plans []tripPlan
	var part tripPlan
	files := 1
	flush := func() {
		if len(part.Units) > 0 {
			plans = append(plans, part)
		}
		part = tripPlan{Bytes: base}
		files = 1
	}
	flush()
	for _, s := range g.Sources {
		u, e := inspectUnit(dir, s)
		if e != nil {
			return nil, e
		}
		add := u.Cost + int64(len(u.Row))
		if add+base > limit {
			if u.ZipSize > limit {
				return nil, fmt.Errorf("單段超過限制 %s", s.Name)
			}
			flush()
			plans = append(plans, tripPlan{[]tripUnit{u}, true, u.ZipSize})
			continue
		}
		if part.Bytes+add > limit || files+u.Files >= 65535 {
			flush()
		}
		part.Units = append(part.Units, u)
		part.Bytes += add
		files += u.Files
	}
	flush()
	if len(plans) > 9999 {
		return nil, fmt.Errorf("行程包數異常")
	}
	return plans, nil
}

type cancellable struct {
	ctx context.Context
	r   io.Reader
}

func (r cancellable) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(p)
}
func copyUnit(ctx context.Context, w *zip.Writer, path, segment string) error {
	z, e := zip.OpenReader(path)
	if e != nil {
		return e
	}
	defer z.Close()
	for _, f := range z.File {
		if !reportAsset.MatchString(f.Name) || !f.Mode().IsRegular() {
			return fmt.Errorf("來源檔案已改變")
		}
		r, e := f.OpenRaw()
		if e != nil {
			return e
		}
		h := &zip.FileHeader{Name: segment + "/" + f.Name, ReaderVersion: 20, Method: f.Method, CRC32: f.CRC32, CompressedSize64: f.CompressedSize64, UncompressedSize64: f.UncompressedSize64, ModifiedTime: f.ModifiedTime, ModifiedDate: f.ModifiedDate}
		dst, e := w.CreateRaw(h)
		if e != nil {
			return e
		}
		n, e := io.Copy(dst, cancellable{ctx, r})
		if e != nil {
			return e
		}
		if uint64(n) != h.CompressedSize64 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}
func writeTrip(ctx context.Context, f *os.File, dir string, m tripManifest, p tripPlan, i, total int) error {
	if p.Solo {
		src, e := os.Open(segmentPath(dir, p.Units[0].Src.Name))
		if e != nil {
			return e
		}
		defer src.Close()
		_, e = io.Copy(f, cancellable{ctx, src})
		return e
	}
	var b strings.Builder
	b.WriteString(indexHead(m, i, total))
	for _, u := range p.Units {
		b.WriteString(u.Row)
	}
	b.WriteString(indexEnd)
	idx := []byte(b.String())
	w := zip.NewWriter(f)
	wr, e := w.CreateRaw(&zip.FileHeader{Name: "index.html", ReaderVersion: 20, Method: zip.Store, CRC32: crc32.ChecksumIEEE(idx), CompressedSize64: uint64(len(idx)), UncompressedSize64: uint64(len(idx)), ModifiedDate: 33})
	if e != nil {
		return e
	}
	if _, e = wr.Write(idx); e != nil {
		return e
	}
	for _, u := range p.Units {
		if e = copyUnit(ctx, w, segmentPath(dir, u.Src.Name), u.Src.Name); e != nil {
			return e
		}
	}
	return w.Close()
}
func verifyTrip(ctx context.Context, name string, want, limit int64) error {
	st, e := os.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Size() != want || st.Size() > limit {
		return fmt.Errorf("行程包大小不符")
	}
	z, e := zip.OpenReader(name)
	if e != nil {
		return e
	}
	defer z.Close()
	buf := make([]byte, 128*1024)
	for _, f := range z.File {
		if f.UncompressedSize64 > uint64(tripLimit) {
			return fmt.Errorf("成員檔過大")
		}
		r, e := f.Open()
		if e != nil {
			return e
		}
		_, e = io.CopyBuffer(io.Discard, cancellable{ctx, r}, buf)
		r.Close()
		if e != nil {
			return e
		}
	}
	return nil
}
func clearSet(d string, m tripManifest) {
	if !generationID.MatchString(m.Version) || !safeDir(d) {
		return
	}
	gen := filepath.Join(d, m.Version)
	if !safeDir(gen) {
		return
	}
	for i, p := range m.Parts {
		if p.Name == partName(m.Route, i+1, len(m.Parts)) {
			os.Remove(filepath.Join(gen, p.Name))
		}
	}
	os.Remove(gen)
}

func publishTrip(ctx context.Context, dir string, g *routeWork, dm bool, limit int64) (err error) {
	m := g.manifest()
	old, ok := published(dir, m.Route)
	if ok && old.Signature == m.Signature {
		return nil
	}
	plans, e := planTrip(dir, g, m, limit)
	if e != nil {
		return e
	}
	if len(plans) == 0 {
		return fmt.Errorf("無可打包內容")
	}
	var required int64
	for _, plan := range plans {
		required += plan.Bytes
	}
	if free() < required+1_000_000_000 {
		return fmt.Errorf("空間不足，建立行程包需 %.1f MB，另需保留 1 GB 供分析", float64(required)/1e6)
	}
	d := tripRoot(dir, m.Route)
	for _, path := range []string{filepath.Dir(d), d} {
		if e = strictDir(path); e != nil {
			return e
		}
	}
	tmp, e := os.MkdirTemp(d, "set-")
	if e != nil {
		return e
	}
	m.Version = filepath.Base(tmp)
	m.PackTime = time.Now().Unix()
	defer func() {
		if err != nil {
			clearSet(d, m)
		}
	}()
	for i, p := range plans {
		m.Parts = append(m.Parts, tripPart{partName(m.Route, i+1, len(plans)), p.Bytes, p.Units[0].Src.Number, p.Units[len(p.Units)-1].Src.Number, len(p.Units)})
	}
	for i, p := range plans {
		if e = ctx.Err(); e != nil {
			return e
		}
		if !online() || config().Path != dir {
			return fmt.Errorf("磁碟已切換")
		}
		name := m.Parts[i].Name
		dst := filepath.Join(tmp, name)
		f, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		e = writeTrip(ctx, f, dir, m, p, i+1, len(plans))
		if e == nil {
			e = f.Sync()
		}
		if ce := f.Close(); e == nil {
			e = ce
		}
		if e != nil {
			return e
		}
		if e = verifyTrip(ctx, dst, p.Bytes, limit); e != nil {
			return e
		}
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	// Do not publish a stale list if the backup worker added another segment.
	groups, e := tripScan(dir, dm, m.Route)
	if e != nil {
		return e
	}
	check := groups[m.Route]
	if check == nil || check.Pending != 0 || check.Live || check.manifest().Signature != m.Signature || !online() || config().Path != dir {
		return fmt.Errorf("行程內容有更新，稍後重試")
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = atomicTripJSON(d, "current.json", m); e != nil {
		return e
	}
	if ok {
		clearSet(d, old)
	}
	return nil
}

// Keep the same disk and compute guards active while writing and checking a large trip.
func guardedPublish(parent context.Context, dir string, g *routeWork, dm bool) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if config().Path != dir || !permitted(ctx) {
					cancel()
					return
				}
			}
		}
	}()
	err := publishTrip(ctx, dir, g, dm, tripLimit)
	if errors.Is(err, context.Canceled) && parent.Err() == nil {
		return fmt.Errorf("磁碟已離線或分析條件已改變，等待重試")
	}
	return err
}

var mergeLock sync.Mutex

func mergeTrips(ctx context.Context, dir string, dm, now bool, only ...string) (int, error) {
	if !mergeLock.TryLock() {
		return 0, fmt.Errorf("正在合併行程")
	}
	defer mergeLock.Unlock()
	groups, err := tripScan(dir, dm, only...)
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for _, g := range groups {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		if g.Pending > 0 || g.Live || len(g.Sources) == 0 {
			continue
		}
		m := g.manifest()
		if old, ok := published(dir, g.Route); ok && old.Signature == m.Signature {
			continue
		}
		if !now && !m.Closed && time.Since(time.Unix(g.Changed, 0)) < tripQuiet {
			continue
		}
		report("合併行程 " + g.Route)
		if !permitted(ctx) {
			return count, fmt.Errorf("合併已暫停，請確認磁碟或分析條件")
		}
		e := guardedPublish(ctx, dir, g, dm)
		if e != nil {
			errs = append(errs, fmt.Errorf("%s 合併失敗 · %w", g.Route, e))
			if !online() {
				break
			}
			continue
		}
		count++
	}
	return count, errors.Join(errs...)
}
