package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type Settings struct {
	Path, ID               string
	Auto, Drive, Loop      bool
	GB, Rate, TransferRate int
	FixedTransfer          bool
	Kinds                  []string
}
type Saved struct {
	Item
	Name              string
	Size, Stamp, When int64
}
type History struct {
	Files   map[string]Saved
	Retired map[string]bool
}
type View struct {
	Config   Settings
	Used     int64
	Message  string
	Online   bool
	Active   bool
	Revision int64
	Speed    speedStatus
	Recovery recoveryStatus
}

var lock sync.RWMutex
var prefs = Settings{GB: 50, Rate: 3, TransferRate: defaultTransferRate, Kinds: []string{"rlog", "road", "wide"}}
var homeDir string
var hist History
var view View
var wake = make(chan bool, 1)
var chooser = func() (string, error) {
	out, e := exec.Command("/usr/bin/osascript", "-e", `POSIX path of (choose folder with prompt "選擇備份位置（將在此建立 C4 Vault 子資料夾）")`).Output()
	if e != nil {
		return "", fmt.Errorf("未選擇資料夾，保留原設定")
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func uid() string            { var b [16]byte; rand.Read(b[:]); return fmt.Sprintf("%x", b) }
func mark(dir string) string { return filepath.Join(dir, ".c4vault-id") }
func present(a Settings) bool {
	if a.ID == "" || len(a.ID) != 32 {
		return false
	}
	fi, e := os.Lstat(mark(a.Path))
	if e != nil || !fi.Mode().IsRegular() || fi.Size() != 32 {
		return false
	}
	b, e := os.ReadFile(mark(a.Path))
	return e == nil && string(b) == a.ID
}
func folder(parent string) (Settings, error) {
	a := config()
	parent, e := filepath.EvalSymlinks(parent)
	if e != nil || !filepath.IsAbs(parent) {
		return a, fmt.Errorf("目標資料夾不存在")
	}
	dir := filepath.Join(parent, "C4 Vault")
	if filepath.Base(parent) == "C4 Vault" {
		dir = parent
	}
	if e = os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return a, e
	}
	fi, e := os.Lstat(dir)
	if e != nil || !fi.IsDir() {
		return a, fmt.Errorf("請選擇實體資料夾")
	}
	a.Path = dir
	a.Auto = false
	a.Drive = false
	a.Loop = false
	if _, e = os.Lstat(mark(dir)); os.IsNotExist(e) {
		f, err := os.OpenFile(mark(dir), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return a, err
		}
		_, err = f.WriteString(uid())
		ce := f.Close()
		if err != nil {
			return a, err
		}
		if ce != nil {
			return a, ce
		}
	}
	b, e := os.ReadFile(mark(dir))
	if e != nil {
		return a, e
	}
	a.ID = string(b)
	if !present(a) || strings.Trim(a.ID, "0123456789abcdef") != "" {
		return a, fmt.Errorf("無效儲存識別碼")
	}
	return a, nil
}
func config() Settings { lock.RLock(); defer lock.RUnlock(); return prefs }
func saveJSON(name string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(homeDir, ".save-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), filepath.Join(homeDir, name))
}
func loadJSON(name string, v any) error {
	b, e := os.ReadFile(filepath.Join(homeDir, name))
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func usage() int64 {
	var n int64
	for _, r := range hist.Files {
		n += r.Size
	}
	return n
}
func record() error {
	lock.Lock()
	view.Used = usage()
	view.Revision++
	lock.Unlock()
	return saveJSON(config().ID+".json", hist)
}
func apply(a Settings) error {
	if a.TransferRate == 0 {
		a.TransferRate = defaultTransferRate
	}
	if a.TransferRate < 1 || a.TransferRate > maxTransferRate {
		return fmt.Errorf("純傳輸限速須為 1 至 %d MB/s", maxTransferRate)
	}
	if a.GB < 1 || a.GB > 100000 || a.Rate < 1 || a.Rate > 5 || len(a.Kinds) == 0 {
		return fmt.Errorf("請選擇檔案，容量至少 1 GB，速度 1 至 5 MB/s")
	}
	for _, k := range a.Kinds {
		if names[k] == nil {
			return fmt.Errorf("未知檔案類型")
		}
	}
	var h History
	if e := loadJSON(a.ID+".json", &h); e != nil && !os.IsNotExist(e) {
		return e
	}
	if h.Files == nil {
		h.Files = map[string]Saved{}
	}
	if h.Retired == nil {
		h.Retired = map[string]bool{}
	}
	if e := saveJSON("settings.json", a); e != nil {
		return e
	}
	_ = saveJSON("slot-"+diskSlot(a)+".json", a)
	hist = h
	rates.reset()
	invalidateRecovery()
	lock.Lock()
	root = a.Path
	prefs = a
	view = View{Config: a, Used: usage(), Revision: time.Now().UnixNano() / 1e6}
	lock.Unlock()
	select {
	case wake <- true:
	default:
	}
	return nil
}
func initDisk() error {
	home, _ := os.UserHomeDir()
	homeDir = filepath.Join(home, "Library", "Application Support", "C4Vault")
	if e := os.MkdirAll(homeDir, 0700); e != nil {
		return e
	}
	var a Settings
	if e := loadJSON("settings.json", &a); os.IsNotExist(e) {
		movies := filepath.Join(home, "Movies")
		if e = os.MkdirAll(movies, 0700); e != nil {
			return e
		}
		a, e = folder(movies)
		if e != nil {
			return e
		}
	} else if e != nil {
		return e
	}
	if diskSlot(a) == "usb" {
		var local Settings
		if loadJSON("slot-mac.json", &local) != nil {
			if b, err := folder(filepath.Join(home, "Movies")); err == nil {
				_ = saveJSON("slot-mac.json", b)
			}
		}
	}
	return apply(a)
}
func safeDir(path string) bool { f, e := os.Lstat(path); return e == nil && f.IsDir() }
func online() bool             { return present(config()) }
func room(ctx context.Context, s string, need int64) error {
	a := config()
	limit := int64(a.GB) * 1e9
	if !present(a) {
		return fmt.Errorf("等待指定儲存裝置")
	}
	if need > limit {
		return fmt.Errorf("單一檔案超過上限")
	}
	if usage()+need <= limit && free() >= need+2e9 {
		return nil
	}
	if !a.Loop {
		return fmt.Errorf("到達上限或保留空間不足，請調高上限或開啟循環")
	}
	if free() < need+2e9 && usage()+need <= limit {
		return fmt.Errorf("裝置需預留 2 GB，請清出空間")
	}
	oldest := map[string]int64{}
	sizes := map[string]int64{}
	for _, r := range hist.Files {
		if r.S == s {
			continue
		}
		if oldest[r.S] == 0 || oldest[r.S] > r.When {
			oldest[r.S] = r.When
		}
		sizes[r.S] += r.Size
	}
	var seq []string
	for k := range oldest {
		seq = append(seq, k)
	}
	sort.Slice(seq, func(i, j int) bool { return oldest[seq[i]] < oldest[seq[j]] })
	var reclaim int64
	var targets []string
	for _, seg := range seq {
		if usage()+need-reclaim <= limit {
			break
		}
		targets = append(targets, seg)
		reclaim += sizes[seg]
	}
	if usage()+need-reclaim > limit || free()+reclaim < need+2e9 {
		return fmt.Errorf("可回收空間不足，請增加容量或手動整理")
	}
	segments.Lock()
	defer segments.Unlock()
	for _, seg := range targets {
		if segments.reading == seg {
			return fmt.Errorf("待分析完成後再循環清理")
		}
	}
	for _, seg := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dir := filepath.Join(root, seg)
		if !valid.MatchString(seg) || !safeDir(dir) || !present(a) {
			return fmt.Errorf("舊備份已移動或裝置離線，已停止清理")
		}
		for k, r := range hist.Files {
			if r.S != seg {
				continue
			}
			path := filepath.Join(dir, r.Name)
			fi, e := os.Lstat(path)
			if e != nil || !fi.Mode().IsRegular() || fi.Size() != r.Size || fi.ModTime().UnixNano() != r.Stamp || filepath.Base(path) != r.Name || !present(a) {
				return fmt.Errorf("舊備份變動，停止清理 %s", seg)
			}
			if e = os.Remove(path); e != nil {
				return e
			}
			delete(hist.Files, k)
			hist.Retired[seg] = true
			if e = record(); e != nil {
				return e
			}
		}
		os.Remove(dir)
	}
	if free() < need+2e9 {
		return fmt.Errorf("裝置空間不足")
	}
	return nil
}
func note(m string) { lock.Lock(); view.Message = m; lock.Unlock() }
func screen() View {
	lock.RLock()
	v := view
	lock.RUnlock()
	v.Online = present(v.Config)
	if v.Online {
		v.Speed = rates.read(v.Config.ID)
	}
	return v
}
var usb = connectedUSB

func connectedUSB() bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	c, e := net.DialTimeout("udp4", "192.168.60.1:7000", time.Second)
	if e != nil {
		return false
	}
	defer c.Close()
	return strings.HasPrefix(c.LocalAddr().String(), "192.168.60.")
}
func checkDrive(ctx context.Context, drive bool) (driveState, error) {
	start := time.Now()
	var p struct {
		OK, Can_toggle bool
		Reason         string
	}
	c, end := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer end()
	if !usb() || read(c, "device/forced_offroad", &p) != nil || !p.OK {
		return driveState{}, fmt.Errorf("無法確認 USB 網路或車況")
	}
	if p.Can_toggle && p.Reason == "" {
		return driveState{}, nil
	}
	if !drive || (p.Reason != "park_required" && p.Reason != "moving") {
		return driveState{}, fmt.Errorf("等待 P 檔、靜止與輔助關閉 (%s)", p.Reason)
	}
	v, err := link(c, "")
	if err != nil && err != legacyLink {
		return driveState{}, err
	}
	if err == nil && v.Current == "transfer" {
		if !v.good() || time.Since(start) > 500*time.Millisecond {
			return driveState{}, fmt.Errorf("等待 C4 本機模型、溫度、記憶體與 NCM 狀態穩定")
		}
		return driveState{true, true, time.Since(start)}, nil
	}
	var health struct {
		Jetlink struct {
			State, Severity string
			Fresh           bool
		}
	}
	if read(c, "egpu/model", &health) != nil || !health.Jetlink.Fresh || health.Jetlink.State != "ready" || health.Jetlink.Severity != "ok" {
		return driveState{}, fmt.Errorf("JetLink 未就緒、健康資料過期或警告，等待恢復")
	}
	if time.Since(start) > 500*time.Millisecond {
		return driveState{}, fmt.Errorf("C4 狀態回應超過 500 ms，等待恢復")
	}
	return driveState{true, false, time.Since(start)}, nil
}

var absent = map[string]time.Time{}

func worker() {
	var next time.Time
	was := false
	for {
		select {
		case <-wake:
			next = time.Time{}
		case <-time.After(2 * time.Second):
		}
		a := config()
		if !a.Auto {
			was = false
			continue
		}
		if !present(a) {
			was = false
			invalidateRecovery()
			rates.reset()
			note("等待原儲存裝置")
			continue
		}
		if was && time.Now().Before(next) {
			continue
		}
		if !job.TryRLock() {
			continue
		}
		was = true
		ctx, end := context.WithCancel(context.Background())
		mu.Lock()
		cancel = end
		state = Progress{}
		mu.Unlock()
		lock.Lock()
		view.Active = true
		lock.Unlock()
		err := automatic(ctx)
		end()
		next = time.Now().Add(15 * time.Second)
		if err != nil {
			note(err.Error())
			next = time.Now().Add(15 * time.Second)
		}
		lock.Lock()
		view.Active = false
		lock.Unlock()
		job.RUnlock()
		if err == nil && hasNewAnalysis.Swap(false) && info().Options.Auto {
			select {
			case nudge <- 1:
			default:
			}
		}
	}
}
