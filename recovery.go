package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// One durable catalog per destination, committed before the first GET. The Mac
// keeps the catalog, so an unplugged volume never becomes a fallback folder.
type routeSnapshot struct {
	Route                            string
	RouteStartEpoch                  float64
	SegmentFolders                   []string
	SegmentCount, SegmentsNextOffset int
	SegmentsHasMore                  bool
}
type indexPage struct {
	OK, HasMore bool
	NextOffset  int
	Routes      []routeSnapshot
}
type backupPlan struct {
	Last     string
	Routes   []routeSnapshot
	Unlisted []string
}
type recoveryStatus struct {
	Pending, Older, Missing, Lost int
	Checked                       int64
}
type cacheState struct {
	id          string
	epoch       uint64
	last        time.Time
	plan        backupPlan
	available   map[string]bool
	local       map[string]bool // Existing, non-managed files never become rotation targets.
	stale       map[string]bool
	held        map[string]bool
	preferOlder bool
}

var cachePlan cacheState
var rescan atomic.Uint64
var hasNewAnalysis atomic.Bool

func invalidateRecovery()             { rescan.Add(1) }
func planFile(a Settings) string      { return "auto-" + a.ID + ".json" }
func updateRecovery(x recoveryStatus) { lock.Lock(); view.Recovery = x; lock.Unlock() }
func indexRoutes(ctx context.Context, offset, limit, segments int) (indexPage, error) {
	var p indexPage
	e := read(ctx, fmt.Sprintf("dashcam/routes?offset=%d&limit=%d&segment_limit=%d&sort=desc", offset, limit, segments), &p)
	if e != nil {
		return p, e
	}
	if !p.OK || (p.HasMore && (p.NextOffset <= offset || p.NextOffset > 1000000 || len(p.Routes) == 0)) {
		return p, fmt.Errorf("行程索引不完整，保留補傳清單")
	}
	return p, nil
}
func expand(ctx context.Context, r routeSnapshot) (routeSnapshot, error) {
	if !routeID.MatchString(r.Route) {
		return r, fmt.Errorf("行程識別碼無效")
	}
	for r.SegmentsHasMore {
		off := r.SegmentsNextOffset
		if off <= 0 || off != len(r.SegmentFolders) || off > 1000000 {
			return r, fmt.Errorf("行程分頁已變更")
		}
		var page struct {
			OK, HasMore bool
			Route       string
			NextOffset  int
			Segments    []string
		}
		if e := read(ctx, fmt.Sprintf("dashcam/segments/%s?offset=%d&limit=300&sort=desc", r.Route, off), &page); e != nil {
			return r, e
		}
		if !page.OK || page.Route != r.Route || len(page.Segments) == 0 {
			return r, fmt.Errorf("片段清單已變更")
		}
		r.SegmentFolders = append(r.SegmentFolders, page.Segments...)
		r.SegmentsHasMore = page.HasMore
		r.SegmentsNextOffset = page.NextOffset
	}
	if r.SegmentCount > 0 && len(r.SegmentFolders) != r.SegmentCount {
		return r, fmt.Errorf("片段數量有變動，等待重試")
	}
	seen := map[string]bool{}
	for _, name := range r.SegmentFolders {
		id, _, ok := splitSegment(name)
		if !ok || id != r.Route || seen[name] {
			return r, fmt.Errorf("片段資料無效或變動中")
		}
		seen[name] = true
	}
	sort.Slice(r.SegmentFolders, func(i, j int) bool {
		_, a, _ := splitSegment(r.SegmentFolders[i])
		_, b, _ := splitSegment(r.SegmentFolders[j])
		return a < b
	})
	return r, nil
}
func knownRoutes(a Settings, p backupPlan) map[string]bool {
	out := map[string]bool{}
	for _, r := range p.Routes {
		out[r.Route] = true
	}
	for _, seg := range p.Unlisted {
		if r, _, ok := splitSegment(seg); ok {
			out[r] = true
		}
	}
	for _, v := range hist.Files {
		if r, _, ok := splitSegment(v.S); ok {
			out[r] = true
		}
	}
	h := filepath.Join(tripBase(a.Path), "TripInputs")
	if safeDir(tripBase(a.Path)) && safeDir(h) {
		entries, _ := os.ReadDir(h)
		for _, f := range entries {
			r := strings.TrimSuffix(f.Name(), ".json")
			if r != f.Name() && routeID.MatchString(r) && f.Type().IsRegular() {
				out[r] = true
			}
		}
	}
	// A 1.9 process can lose power before the first transfer has entered history.
	ls, _ := os.ReadDir(a.Path)
	for _, f := range ls {
		r, _, ok := splitSegment(f.Name())
		if !ok || !f.IsDir() || hist.Retired[f.Name()] {
			continue
		}
		if regular(filepath.Join(a.Path, f.Name(), receiving)) {
			cachePlan.held[f.Name()] = true
			out[r] = true
			continue
		}
		if out[r] {
			continue
		}
		fs, _ := os.ReadDir(filepath.Join(a.Path, f.Name()))
		for _, v := range fs {
			if strings.HasPrefix(v.Name(), ".partial-"+a.ID+"-") || v.Name() == receiving {
				out[r] = true
				break
			}
		}
	}
	return out
}

// Keep individual vanished segments visible, even if the route still exists.
func trackMissing(old backupPlan, next *backupPlan, a Settings) {
	active := map[string]bool{}
	for _, r := range next.Routes {
		for _, seg := range r.SegmentFolders {
			active[seg] = true
		}
	}
	seen := map[string]bool{}
	add := func(seg string) {
		if _, _, ok := splitSegment(seg); !ok || seen[seg] || active[seg] || hist.Retired[seg] {
			return
		}
		for _, k := range a.Kinds {
			key := seg + "/" + k
			if _, ok := hist.Files[key]; !ok || cachePlan.stale[key] {
				next.Unlisted = append(next.Unlisted, seg)
				seen[seg] = true
				return
			}
		}
	}
	next.Unlisted = nil
	for _, seg := range old.Unlisted {
		add(seg)
	}
	for _, r := range old.Routes {
		for _, seg := range r.SegmentFolders {
			add(seg)
		}
	}
}
func reconcile(a Settings) error {
	changed := false
	for k, v := range hist.Files {
		if hist.Retired[v.S] {
			continue
		}
		validName := false
		for _, n := range names[v.K] {
			if v.Name == n {
				validName = true
			}
		}
		if !valid.MatchString(v.S) || !validName || k != v.S+"/"+v.K {
			return fmt.Errorf("備份記錄無效，停止核對")
		}
		folder := filepath.Join(a.Path, v.S)
		if st, e := os.Lstat(folder); e == nil && !st.IsDir() {
			return fmt.Errorf("備份資料夾已變更")
		}
		path := filepath.Join(folder, v.Name)
		st, e := os.Lstat(path)
		if os.IsNotExist(e) {
			if !present(a) {
				return fmt.Errorf("等待指定磁碟")
			}
			delete(hist.Files, k)
			changed = true
			continue
		}
		if e != nil {
			return e
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("舊檔類型有變更，保留原檔 %s", v.S)
		}
		if st.Size() != v.Size {
			// Never replace or delete a changed final file. Keep a second name for
			// recovery, and only schedule it after rechecking that C4 has a source.
			cachePlan.stale[k] = true
		}
	}
	if changed {
		if !present(a) {
			return fmt.Errorf("等待指定磁碟")
		}
		return record()
	}
	return nil
}
func catalog(ctx context.Context, a Settings) error {
	epoch := rescan.Load()
	cold := cachePlan.id != a.ID || cachePlan.epoch != epoch
	if cold {
		var plan backupPlan
		if err := loadJSON(planFile(a), &plan); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("無法讀取補傳清單，已保留記錄 %w", err)
		}
		cachePlan = cacheState{epoch: epoch, id: a.ID, plan: plan, local: map[string]bool{}, stale: map[string]bool{}, held: map[string]bool{}}
		if e := reconcile(a); e != nil {
			invalidateRecovery()
			return e
		}
		absent = map[string]time.Time{}
	}
	// Outside startup/reconnect only refresh the latest route, except when the
	// route changes or the periodic inventory is due.
	if !cold && time.Since(cachePlan.last) < 5*time.Minute {
		p, e := indexRoutes(ctx, 0, 1, 2000)
		if e != nil {
			return e
		}
		if len(p.Routes) > 0 && p.Routes[0].Route == cachePlan.plan.Last && len(cachePlan.plan.Routes) > 0 {
			r, e := expand(ctx, p.Routes[0])
			if e != nil {
				return e
			}
			prev := cachePlan.plan.Routes[0]
			if prev.Route == r.Route && sameSegments(prev.SegmentFolders, r.SegmentFolders) {
				return nil
			}
			if prev.Route == r.Route && len(r.SegmentFolders) > 0 {
				next := cachePlan.plan
				next.Routes = append([]routeSnapshot{r}, next.Routes[1:]...)
				trackMissing(cachePlan.plan, &next, a)
				if e = saveJSON(planFile(a), next); e != nil {
					return e
				}
				cachePlan.plan = next
				if present(a) {
					rememberRoute(a.Path, r.SegmentFolders, int64(r.RouteStartEpoch))
				}
				return nil
			}
		}
	}
	note("核對歷次行程與磁碟檔案…")
	known := knownRoutes(a, cachePlan.plan)
	var all []routeSnapshot
	seen := map[string]bool{}
	anchor := -1
	for off := 0; ; {
		p, e := indexRoutes(ctx, off, 40, 1)
		if e != nil {
			return e
		}
		for _, r := range p.Routes {
			if seen[r.Route] || !routeID.MatchString(r.Route) {
				return fmt.Errorf("行程清單變動，稍後再檢查")
			}
			seen[r.Route] = true
			if r.Route == cachePlan.plan.Last {
				anchor = len(all)
			}
			all = append(all, r)
		}
		if !p.HasMore {
			break
		}
		off = p.NextOffset
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if len(all) == 0 {
		return fmt.Errorf("等待已完成片段")
	}
	// Recover trips recorded since the last successful scan. An unrecognized
	// disk's entire archive is never silently enrolled in rotation.
	if cachePlan.plan.Last == "" {
		for i, r := range all {
			if known[r.Route] {
				anchor = i
				break
			}
		}
	}
	next := backupPlan{Last: all[0].Route}
	available := map[string]bool{}
	for i, v := range all {
		if i != 0 && i >= anchor && !known[v.Route] {
			continue
		}
		if !present(a) || ctx.Err() != nil {
			return fmt.Errorf("已停止核對，請檢查磁碟")
		}
		r, e := expand(ctx, v)
		if e != nil {
			return e
		}
		if len(r.SegmentFolders) == 0 {
			continue
		}
		next.Routes = append(next.Routes, r)
		available[r.Route] = true
		rememberRoute(a.Path, r.SegmentFolders, int64(r.RouteStartEpoch))
	}
	if len(next.Routes) == 0 || next.Routes[0].Route != next.Last {
		return fmt.Errorf("等待行程索引穩定")
	}
	// Preserve missing routes to distinguish a rolled-off C4 file from success.
	for _, r := range cachePlan.plan.Routes {
		if !available[r.Route] && routeID.MatchString(r.Route) && needsRoute(r, a) {
			next.Routes = append(next.Routes, r)
		}
	}
	if !present(a) {
		return fmt.Errorf("等待指定儲存裝置")
	}
	trackMissing(cachePlan.plan, &next, a)
	if e := saveJSON(planFile(a), next); e != nil {
		return e
	}
	cachePlan.plan = next
	cachePlan.last = time.Now()
	cachePlan.available = available
	return nil
}
func sameSegments(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func needsRoute(r routeSnapshot, a Settings) bool {
	for _, s := range r.SegmentFolders {
		if hist.Retired[s] {
			continue
		}
		for _, k := range a.Kinds {
			if _, ok := hist.Files[s+"/"+k]; !ok {
				return true
			}
		}
	}
	return false
}

type segmentJob struct {
	name  string
	kinds []string
}

func queue(a Settings) ([]segmentJob, recoveryStatus) {
	var latest, older []segmentJob
	st := recoveryStatus{Checked: cachePlan.last.Unix()}
	for _, seg := range cachePlan.plan.Unlisted {
		if hist.Retired[seg] {
			continue
		}
		for _, k := range a.Kinds {
			key := seg + "/" + k
			if _, ok := hist.Files[key]; !ok || cachePlan.stale[key] {
				st.Lost++
			}
		}
	}
	for _, r := range cachePlan.plan.Routes {
		for _, s := range r.SegmentFolders {
			if hist.Retired[s] {
				continue
			}
			t := segmentJob{name: s}
			for _, k := range a.Kinds {
				key := s + "/" + k
				if _, ok := hist.Files[key]; ok && !cachePlan.stale[key] || cachePlan.local[key] {
					continue
				}
				if !cachePlan.available[r.Route] {
					st.Lost++
					continue
				}
				if time.Now().Before(absent[a.ID+key]) {
					st.Missing++
					continue
				}
				t.kinds = append(t.kinds, k)
			}
			if len(t.kinds) > 0 {
				st.Pending++
				if r.Route == cachePlan.plan.Last {
					latest = append(latest, t)
				} else {
					older = append(older, t)
					st.Older++
				}
			} else if cachePlan.available[r.Route] && cachePlan.held[s] {
				if safeDir(filepath.Join(a.Path, s)) {
					finishReceiving(a, s)
				}
			}
		}
	}
	// Alternate the current drive and previous drives, including after a reboot.
	if cachePlan.preferOlder {
		latest, older = older, latest
	}
	var result []segmentJob
	for j := 0; j < len(latest) || j < len(older); j++ {
		if j < len(latest) {
			result = append(result, latest[j])
		}
		if j < len(older) {
			result = append(result, older[j])
		}
	}
	return result, st
}
func beginReceiving(a Settings, s string) error {
	if !present(a) {
		return fmt.Errorf("指定磁碟未掛載")
	}
	d := filepath.Join(a.Path, s)
	if err := strictDir(d); err != nil {
		return err
	}
	f := filepath.Join(d, receiving)
	if _, e := os.Lstat(f); e == nil {
		var owner string
		if !tinyJSON(f, &owner) || owner != a.ID {
			return fmt.Errorf("待補檔案的磁碟識別碼不同")
		}
		return nil
	}
	if e := atomicTripJSON(d, receiving, a.ID); e != nil {
		return e
	}
	cachePlan.held[s] = true
	return nil
}
func finishReceiving(a Settings, s string) error {
	if !present(a) {
		return fmt.Errorf("指定磁碟未掛載")
	}
	d := filepath.Join(a.Path, s)
	path := filepath.Join(d, receiving)
	var id string
	if !safeDir(d) || !tinyJSON(path, &id) || id != a.ID {
		return fmt.Errorf("尚未完成片段核對")
	}
	if e := os.Remove(path); e != nil {
		return e
	}
	delete(cachePlan.held, s)
	hasNewAnalysis.Store(true)
	return nil
}
func recoverManaged(ctx context.Context, a Settings, i Item) error {
	key := i.S + "/" + i.K
	if !cachePlan.stale[key] {
		return nil
	}
	rec := hist.Files[key]
	x, e := i.inspect(ctx)
	if e != nil {
		return e
	}
	if x.Size == 0 {
		return nil
	}
	if x.Name != rec.Name || x.Size != rec.Size || !present(a) {
		return fmt.Errorf("來源已變更，保留舊檔 %s", i.S)
	}
	p := filepath.Join(a.Path, i.S, rec.Name)
	st, e := os.Lstat(p)
	if e != nil || !st.Mode().IsRegular() || st.Size() >= rec.Size {
		return fmt.Errorf("同名備份有變動，保留原檔 %s", i.S)
	}
	if e = os.Rename(p, p+".incomplete-"+uid()); e != nil {
		return e
	}
	delete(hist.Files, key)
	delete(cachePlan.stale, key)
	return record()
}
func automatic(ctx context.Context) (err error) {
	a := config()
	if !a.Auto || !present(a) {
		return nil
	}
	if _, e := mode(ctx, a.Drive); e != nil {
		rates.reset()
		invalidateRecovery()
		return e
	}
	if e := catalog(ctx, a); e != nil {
		invalidateRecovery()
		return e
	}
	jobs, st := queue(a)
	updateRecovery(st)
	defer func() {
		if present(a) {
			_, st = queue(a)
			updateRecovery(st)
		}
	}()
	defer reserve("")
	done := 0
	start := time.Now()
	var errs []error
	for _, t := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if done >= 4 || done > 0 && time.Since(start) > 45*time.Second {
			break
		}
		if hist.Retired[t.name] || !reserve(t.name) {
			continue
		}
		if e := beginReceiving(a, t.name); e != nil {
			return e
		}
		complete := true
		for _, k := range t.kinds {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			i := Item{t.name, k}
			key := i.S + "/" + k
			label := "備份"
			if id, _, _ := splitSegment(i.S); id != cachePlan.plan.Last {
				label = "補傳"
			}
			note(label + " " + i.S + " · " + k)
			if e := recoverManaged(ctx, a, i); e != nil {
				errs = append(errs, e)
				complete = false
				break
			}
			x, e := transferMode(ctx, i, a.Drive)
			if e != nil {
				return e
			}
			if x.Size == 0 {
				if cachePlan.stale[key] {
					complete = false
					errs = append(errs, fmt.Errorf("舊檔大小不符且 C4 暫缺 %s", i.S))
					break
				}
				absent[a.ID+key] = time.Now().Add(20 * time.Minute)
				continue
			}
			if _, ok := hist.Files[key]; !ok && x.Local {
				cachePlan.local[key] = true
			}
		}
		if complete {
			if e := finishReceiving(a, t.name); e != nil {
				return e
			}
			id, _, _ := splitSegment(t.name)
			cachePlan.preferOlder = id == cachePlan.plan.Last
			done++
		}
		reserve("")
	}
	note(fmt.Sprintf("本輪完成 %d 段，已核對 %d 趟", done, len(cachePlan.plan.Routes)))
	return errors.Join(errs...)
}
