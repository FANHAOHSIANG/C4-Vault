package main

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed uv.json
var uvMeta []byte

type analysisPrefs struct {
	Auto, DM, RoadReview, VSM bool
	Windows                   *windowsConfig `json:",omitempty"`
	Mount                     string         `json:",omitempty"`
	Device                    int
}
type analysisView struct {
	Options           analysisPrefs
	Busy, Ready       bool
	Message, Location string
	Count             int
}

var ana sync.Mutex
var analysis analysisView
var killAnalysis context.CancelFunc
var engineDir, envDir, py string
var nudge = make(chan int, 1)

func info() analysisView {
	ana.Lock()
	defer ana.Unlock()
	v := analysis
	v.Location = config().Path
	_, e := os.Stat(filepath.Join(envDir, "complete"))
	_, pe := os.Stat(py)
	v.Ready = e == nil && pe == nil
	return v
}
func report(s string) { ana.Lock(); analysis.Message = s; ana.Unlock() }
func setupPaths() {
	exe, _ := os.Executable()
	engineDir = filepath.Join(filepath.Dir(exe), "engine")
	if runtime.GOOS == "darwin" {
		engineDir = filepath.Join(filepath.Dir(filepath.Dir(exe)), "Resources", "engine")
	}
	envDir = filepath.Join(homeDir, "Analysis-1.3")
	py = filepath.Join(envDir, "venv", "bin", "python")
	if runtime.GOOS == "windows" {
		py = filepath.Join(envDir, "venv", "Scripts", "python.exe")
	}
	loadJSON("analysis-settings.json", &analysis.Options)
}
func startCenter() {
	setupPaths()
	go func() {
		for {
			select {
			case <-nudge:
			case <-time.After(45 * time.Second):
			}
			v := info()
			if !online() || v.Busy {
				continue
			}
			if v.Ready && v.Options.Auto {
				begin("auto", nil)
			} else if v.Options.Auto && safeDir(tripBase(v.Location)) {
				begin("backfill", nil)
			}
		}
	}()
}
func proc(ctx context.Context, bin string, args ...string) error {
	c := exec.CommandContext(ctx, bin, args...)
	hideWindow(c)
	c.Dir = engineDir
	c.Env = append(os.Environ(), "PYTHONUTF8=1", "PYTHONDONTWRITEBYTECODE=1", "UV_NO_CONFIG=1", "UV_NO_PROGRESS=1", "UV_PYTHON_INSTALL_DIR="+filepath.Join(envDir, "python"), "UV_CACHE_DIR="+filepath.Join(envDir, "cache"))
	r, e := c.StdoutPipe()
	if e != nil {
		return e
	}
	c.Stderr = c.Stdout
	if e = c.Start(); e != nil {
		return e
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 2048), 1024*1024)
	last := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			if len(line) > 550 {
				line = line[:550]
			}
			last = line
			report(line)
		}
	}
	if e = c.Wait(); e != nil {
		return fmt.Errorf("%v · %s", e, last)
	}
	return ctx.Err()
}
func install(ctx context.Context) error {
	if err := os.MkdirAll(envDir, 0700); err != nil {
		return err
	}
	var wheels [][]string
	json.Unmarshal(uvMeta, &wheels)
	row := wheels[0]
	uv := "uv"
	req := "aarch64-apple-darwin.txt"
	if runtime.GOOS == "windows" {
		row = wheels[1]
		uv += ".exe"
		req = "x86_64-pc-windows-msvc.txt"
	}
	report("下載及核對安裝工具…")
	q, _ := http.NewRequestWithContext(ctx, "GET", row[1], nil)
	res, e := (&http.Client{Timeout: 4 * time.Minute}).Do(q)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	dst := filepath.Join(envDir, "tool.whl")
	f, e := os.Create(dst)
	if e != nil {
		return e
	}
	defer os.Remove(dst)
	h := sha256.New()
	_, e = io.Copy(io.MultiWriter(h, f), io.LimitReader(res.Body, 55<<20))
	f.Close()
	if e != nil || fmt.Sprintf("%x", h.Sum(nil)) != row[2] {
		return fmt.Errorf("安裝工具核對失敗，請檢查網路")
	}
	z, e := zip.OpenReader(dst)
	if e != nil {
		return e
	}
	defer z.Close()
	bin := filepath.Join(envDir, uv)
	found := false
	for _, m := range z.File {
		if filepath.Base(m.Name) != uv {
			continue
		}
		in, e := m.Open()
		if e != nil {
			return e
		}
		defer in.Close()
		out, e := os.OpenFile(bin, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0700)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, in)
		ce := out.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		found = true
		break
	}
	if !found {
		return fmt.Errorf("安裝工具缺失")
	}
	report("建立獨立 Python 3.12 環境…")
	os.Remove(filepath.Join(envDir, "complete"))
	if e = proc(ctx, bin, "venv", "--managed-python", "--python", "3.12", "--clear", filepath.Join(envDir, "venv")); e != nil {
		return e
	}
	if e = proc(ctx, bin, "pip", "install", "--python", py, "--only-binary", ":all:", "-r", filepath.Join(engineDir, req)); e != nil {
		return e
	}
	if e = proc(ctx, py, "-I", "-B", "-c", "import sys;sys.path.insert(0,sys.argv[1]);import analyze; analyze.Detector(-1)", engineDir); e != nil {
		return e
	}
	return os.WriteFile(filepath.Join(envDir, "complete"), []byte("1.3"), 0600)
}
func sources(dir string, dm bool) string {
	var b strings.Builder
	for _, k := range []string{"rlog", "road", "wide", "driver"} {
		if k == "driver" && !dm {
			continue
		}
		for _, n := range names[k] {
			st, e := os.Lstat(filepath.Join(dir, n))
			if e == nil && st.Mode().IsRegular() && st.Size() > 0 {
				fmt.Fprintf(&b, "%s-%d-%d;", n, st.Size(), st.ModTime().UnixNano())
				break
			}
		}
		if k == "rlog" && b.Len() == 0 {
			return ""
		}
	}
	return b.String()
}
func permitted(ctx context.Context) bool {
	return online() && allowReview(ctx, info().Options.RoadReview)
}
func analyzeBatch(ctx context.Context, selected []Item, auto bool, redo ...bool) error {
	shared := false
	if auto && info().Options.RoadReview {
		v, e := link(ctx, "")
		shared = e == nil && v.good()
	}
	if shared {
		if !job.TryRLock() {
			return fmt.Errorf("等待備份設定完成")
		}
		defer job.RUnlock()
	} else if !job.TryLock() {
		return fmt.Errorf("正在備份或匯出，請稍後再試")
	}
	if !shared {
		defer job.Unlock()
	}
	defer pin("")
	if !permitted(ctx) {
		return fmt.Errorf("等待磁碟、JetLink 完全退出或停車條件")
	}
	a := info().Options
	dir := config().Path
	schema := profile(dir, a.VSM)
	if schema == "" || a.DM && a.VSM {
		return fmt.Errorf("請先校正目前磁碟的 VSM 側窗，完整 DM 與 VSM 不可同時使用")
	}
	var segs []string
	seen := map[string]bool{}
	if len(selected) > 0 {
		for _, it := range selected {
			if valid.MatchString(it.S) && !seen[it.S] {
				segs = append(segs, it.S)
				seen[it.S] = true
			}
		}
	} else {
		ls, e := os.ReadDir(dir)
		if e != nil {
			return e
		}
		for _, d := range ls {
			if d.IsDir() && valid.MatchString(d.Name()) {
				segs = append(segs, d.Name())
			}
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] > segs[j] })
	skipped, waiting := 0, 0
	count := 0
	failed := 0
	var last error
	// Complete each route before the next one starts in a multi-trip batch.
	var previous string
	mergedEarlier := 0
	for _, s := range segs {
		if !auto {
			route, _, _ := splitSegment(s)
			if previous != "" && previous != route {
				// The final scan retries and reports failures without interrupting other trips.
				n, _ := mergeTrips(ctx, dir, a.DM, true, previous)
				mergedEarlier += n
			}
			previous = route
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !pin(s) {
			continue
		}
		d := filepath.Join(dir, s)
		if !safeDir(d) || regular(filepath.Join(d, receiving)) {
			continue
		}
		sig := inputSignature(d, a, schema)
		if sig == "" {
			continue
		}

		target := filepath.Join(dir, "C4-Analysis", s)
		if (len(redo) == 0 || !redo[0]) && len(selected) == 0 && finished(target, sig) {
			skipped++
			continue
		}
		if auto && time.Now().Before(retryAfter[d]) {
			waiting++
			continue
		}
		if !online() {
			return fmt.Errorf("等待指定磁碟")
		}
		stamp := filepath.Join(target, "finished.txt")
		if safeDir(filepath.Dir(target)) && safeDir(target) {
			if e := os.Remove(stamp); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
		if !permitted(ctx) {
			return fmt.Errorf("車況或儲存裝置不符，暫停分析")
		}
		report("分析 " + s)
		args := []string{"-I", "-B", "-X", "utf8", "-u", filepath.Join(engineDir, "analyze.py"), d, "--device", fmt.Sprint(a.Device)}
		if a.VSM {
			args = append(args, "--vsm", strings.TrimPrefix(schema, "1.11-vsm:"))
		} else if a.DM {
			args = append(args, "--dm")
		}
		c, end := context.WithCancel(ctx)
		go func() {
			for {
				select {
				case <-c.Done():
					return
				case <-time.After(650 * time.Millisecond):
					if shared {
						v, e := link(c, "")
						if e != nil || !v.good() || !online() {
							end()
							return
						}
					} else if !permitted(c) {
						end()
						return
					}
				}
			}
		}()
		e := proc(c, py, args...)
		interrupted := c.Err() != nil
		end()
		if interrupted {
			return fmt.Errorf("分析已暫停，請確認車況與儲存裝置")
		}
		if e != nil {
			failed++
			last = e
			if auto {
				retryAfter[d] = time.Now().Add(10 * time.Minute)
				break
			}
			continue
		}
		if !online() || inputSignature(d, a, profile(dir, a.VSM)) != sig {
			return fmt.Errorf("裝置或來源已改變，未標記完成")
		}
		delete(retryAfter, d)
		if e = markDone(target, sig); e != nil {
			return e
		}

		count++
		ana.Lock()
		analysis.Count++
		ana.Unlock()
		if auto {
			break
		}
	}
	pin("")
	merged, err := mergeTrips(ctx, dir, a.DM, !auto)
	merged += mergedEarlier
	if err != nil {
		return err
	}
	if merged > 0 && failed == 0 {
		report(fmt.Sprintf("已更新 %d 趟行程包，完成 %d 段，跳過 %d 段", merged, count, skipped))
		return nil
	}
	if failed > 0 {
		return fmt.Errorf("完成 %d，失敗 %d · %v", count, failed, last)
	}
	if count == 0 && skipped == 0 && !auto {
		return fmt.Errorf("未找到 rlog。請選取已備份的片段或其上層 C4 Vault 資料夾")
	}
	if count > 0 {
		report(fmt.Sprintf("本輪完成 %d 段，跳過 %d 段", count, skipped))
	} else {
		report(fmt.Sprintf("已跳過 %d 段，等待重試 %d 段，暫無新片段", skipped, waiting))
	}
	return nil
}
func mergeOnly(ctx context.Context, now bool) error {
	if !job.TryLock() {
		return fmt.Errorf("正在處理其他工作，請稍後再試")
	}
	defer job.Unlock()
	if !permitted(ctx) {
		return fmt.Errorf("等待指定磁碟或分析條件")
	}
	n, err := mergeTrips(ctx, config().Path, info().Options.DM, now)
	if err == nil {
		report(fmt.Sprintf("更新 %d 趟，未變動的行程已略過。待分析片段會在完成後合併。", n))
	}
	return err
}
func begin(op string, items []Item) error {
	v := info()
	if op != "install" && op != "merge" && op != "backfill" && !v.Ready {
		return fmt.Errorf("請先安裝分析引擎")
	}
	ana.Lock()
	if analysis.Busy {
		ana.Unlock()
		return fmt.Errorf("分析作業進行中")
	}
	ctx, end := context.WithCancel(context.Background())
	killAnalysis = end
	analysis.Busy = true
	analysis.Message = "準備中"
	ana.Unlock()
	go func() {
		defer end()
		var err error
		if op == "install" {
			if !computeOK(ctx) {
				err = fmt.Errorf("請先停車並退出 JetLink 再安裝")
			} else {
				err = install(ctx)
			}
			if err == nil {
				report("引擎安裝完成")
			}
		} else {
			if op == "merge" || op == "backfill" {
				err = mergeOnly(ctx, op == "merge")
			} else {
				err = analyzeBatch(ctx, items, op == "auto", op == "redo")
			}
		}
		ana.Lock()
		analysis.Busy = false
		if err != nil {
			analysis.Message = err.Error()
		}
		ana.Unlock()
	}()
	return nil
}
func centerApi(op string, items []Item, opts analysisPrefs) (any, error) {
	switch op {
	case "ai-vsm-frame", "ai-vsm-save":
		return windowAPI(op, items, opts)
	case "ai-merge":
		return true, begin("merge", nil)
	case "ai-trips":
		dir := filepath.Join(tripBase(config().Path), "Trips")
		if !online() || !safeDir(filepath.Dir(dir)) || !safeDir(dir) {
			return nil, fmt.Errorf("尚無行程包，請等分析完成後再開啟")
		}
		return true, openLocal(dir)
	case "ai-status":
		v := info()
		if online() {
			v.Options.Windows, _ = readMask(v.Location)
		}
		return v, nil
	case "ai-open":
		dir := filepath.Join(config().Path, "C4-Analysis")
		if !online() || !safeDir(dir) {
			return nil, fmt.Errorf("尚無分析資料夾")
		}
		return true, openLocal(dir)
	case "ai-settings":
		opts.Windows = nil
		opts.Mount = ""
		if opts.VSM && (opts.DM || !online() || profile(config().Path, true) == "") {
			return nil, fmt.Errorf("請先完成本磁碟的側窗校正，並關閉完整 DM 影片")
		}

		if opts.Device < -1 || opts.Device > 4 {
			return nil, fmt.Errorf("不支援此裝置")
		}
		ana.Lock()
		if analysis.Busy {
			ana.Unlock()
			return nil, fmt.Errorf("請先停止分析")
		}
		e := saveJSON("analysis-settings.json", opts)
		if e == nil {
			analysis.Options = opts
		}
		ana.Unlock()
		if e == nil && opts.Auto {
			select {
			case nudge <- 1:
			default:
			}
		}
		return true, e
	case "ai-stop":
		ana.Lock()
		if killAnalysis != nil {
			killAnalysis()
		}
		analysis.Options.Auto = false
		e := saveJSON("analysis-settings.json", analysis.Options)
		ana.Unlock()
		return true, e
	case "ai-install":
		return true, begin("install", nil)
	case "ai-selected":
		if len(items) == 0 {
			return nil, fmt.Errorf("請選擇片段")
		}
		return true, begin("selected", items)
	case "ai-redo":
		return true, begin("redo", nil)
	case "ai-all":
		return true, begin("all", nil)
	}
	return nil, fmt.Errorf("未知操作")
}
