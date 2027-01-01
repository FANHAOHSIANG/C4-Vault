package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed index.html
var page string
var base = "http://192.168.60.1:7000/api/"
var root string
var client = &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, DisableCompression: true, ResponseHeaderTimeout: 12 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 15 * time.Minute}
var valid = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}--[0-9]+$")
var names = map[string][]string{"road": {"fcamera.hevc", "fcamera.ts", "fcamera.mp4"}, "wide": {"ecamera.hevc", "ecamera.ts", "ecamera.mp4"}, "driver": {"dcamera.hevc"}, "rlog": {"rlog.zst", "rlog.bz2", "rlog"}}

type Item struct{ S, K string }
type Info struct {
	Size  int64
	Local bool
	Name  string
}
type Progress struct {
	Label              string
	Bytes, Total, Free int64
	Speed              float64
}

var mu sync.Mutex
var job sync.RWMutex
var state Progress
var cancel context.CancelFunc

func free() int64 {
	var s syscall.Statfs_t
	if syscall.Statfs(config().Path, &s) != nil {
		return 0
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
func request(ctx context.Context, method, path string) (*http.Response, error) {
	if !usb() {
		return nil, fmt.Errorf("等待 USB 網路")
	}
	q, e := http.NewRequestWithContext(ctx, method, base+path, nil)
	if e != nil {
		return nil, e
	}
	return client.Do(q)
}
func read(ctx context.Context, path string, v any) error {
	r, e := request(ctx, "GET", path)
	if e != nil {
		return fmt.Errorf("無法連線，請確認 JetLink 已開啟並接妥 USB-C")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("C4 回應 %d", r.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(v) != nil {
		return fmt.Errorf("C4 資料格式不符")
	}
	return nil
}
func park(ctx context.Context) error { _, e := mode(ctx, false); return e }
func (i Item) path() string          { return "dashcam/download/" + i.S + "/" + i.K }
func (i Item) inspect(ctx context.Context) (Info, error) {
	var info Info
	r, e := request(ctx, "HEAD", i.path())
	if e != nil {
		return info, e
	}
	defer r.Body.Close()
	if r.StatusCode == 404 {
		return info, nil
	}
	if r.StatusCode != 200 || r.ContentLength <= 0 {
		return info, fmt.Errorf("無法確認檔案大小 (%d)", r.StatusCode)
	}
	_, p, _ := mime.ParseMediaType(r.Header.Get("Content-Disposition"))
	for _, n := range names[i.K] {
		if strings.HasSuffix(p["filename"], "--"+n) || p["filename"] == n {
			info.Name = n
			break
		}
	}
	if info.Name == "" {
		return info, fmt.Errorf("無法辨識原始檔名")
	}
	info.Size = r.ContentLength
	f, e := os.Lstat(filepath.Join(config().Path, i.S, info.Name))
	info.Local = e == nil && f.Mode().IsRegular() && f.Size() == info.Size
	return info, nil
}
func transfer(ctx context.Context, i Item) (Info, error) {
	return transferMode(ctx, i, false)
}
func transferMode(ctx context.Context, i Item, drive bool) (Info, error) {
	if !online() {
		return Info{}, fmt.Errorf("指定儲存裝置離線")
	}
	baseline, e := checkDrive(ctx, drive)
	moving := baseline.moving
	if e != nil {
		return Info{}, e
	}
	info, e := i.inspect(ctx)
	if e != nil || info.Size == 0 || info.Local {
		return info, e
	}
	dir := filepath.Join(root, i.S)
	if e = os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return info, e
	}
	if !safeDir(dir) || !online() {
		return info, fmt.Errorf("儲存路徑已變動")
	}
	dst := filepath.Join(dir, info.Name)
	if _, e = os.Lstat(dst); !os.IsNotExist(e) {
		return info, fmt.Errorf("同名檔大小不同，請先移開舊檔")
	}
	if ctx.Err() != nil {
		return info, ctx.Err()
	}
	if e = room(ctx, i.S, info.Size); e != nil {
		return info, e
	}
	latest, e := checkDrive(ctx, drive)
	if e != nil {
		return info, e
	}
	if latest.moving != moving || latest.transfer != baseline.transfer {
		return info, fmt.Errorf("車況已改變，稍後再試")
	}
	baseline = latest
	var rate, delivered atomic.Int64
	rate.Store(int64(rates.start(config(), baseline)))
	c, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	defer func() { stop(); <-done }()
	go func() {
		defer close(done)
		t := time.NewTicker(time.Second)
		last := time.Now()
		defer t.Stop()
		for {
			select {
			case <-c.Done():
				return
			case <-t.C:
				v, err := checkDrive(c, drive)
				if err != nil || v.moving != moving || v.transfer != baseline.transfer || !online() {
					rates.reset()
					stop()
					return
				}
				now := time.Now()
				rate.Store(int64(rates.update(v, float64(delivered.Swap(0))/1e6/now.Sub(last).Seconds())))
				last = now
			}
		}
	}()
	r, e := request(c, "GET", i.path())
	if e != nil {
		return info, e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || r.ContentLength != info.Size {
		return info, fmt.Errorf("檔案有變動，請重試")
	}
	if !online() {
		return info, fmt.Errorf("拔除後暫停")
	}
	partial := filepath.Join(dir, ".partial-"+config().ID+"-"+i.K)
	f, e := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(e) && online() {
		if st, err := os.Lstat(partial); err == nil && st.Mode().IsRegular() {
			if err = os.Remove(partial); err == nil {
				f, e = os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			}
		}
	}
	if e != nil {
		return info, e
	}
	defer func() {
		if online() {
			os.Remove(f.Name())
		}
	}()
	defer f.Close()
	start := time.Now()
	buf := make([]byte, 64*1024)
	var meter pacing
	lastCheck := time.Now()
	var b int64
	for {
		n, err := r.Body.Read(buf)
		if c.Err() != nil {
			return info, fmt.Errorf("已暫停，請確認 P 檔或連線")
		}
		if n > 0 {
			if time.Since(lastCheck) > 250*time.Millisecond {
				if !online() {
					return info, fmt.Errorf("已拔除儲存裝置")
				}
				lastCheck = time.Now()
			}
			if moving {
				if e = meter.wait(c, n, int(rate.Load())); e != nil {
					return info, fmt.Errorf("已暫停，請確認車況或連線")
				}
			}
			if _, e = f.Write(buf[:n]); e != nil {
				return info, e
			}
			b += int64(n)
			delivered.Add(int64(n))
			mu.Lock()
			state = Progress{i.S + " / " + info.Name, b, info.Size, 0, float64(b) / time.Since(start).Seconds()}
			mu.Unlock()
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return info, err
		}
	}
	if b != info.Size {
		return info, io.ErrUnexpectedEOF
	}
	if e = f.Sync(); e != nil {
		return info, e
	}
	if e = f.Close(); e != nil {
		return info, e
	}
	if c.Err() != nil {
		return info, c.Err()
	}
	if !online() {
		return info, fmt.Errorf("儲存裝置已拔除")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		return info, fmt.Errorf("同名檔已存在")
	}
	if e = os.Rename(f.Name(), dst); e != nil {
		return info, e
	}
	st, err := os.Lstat(dst)
	if err != nil {
		return info, err
	}
	hist.Files[i.S+"/"+i.K] = Saved{i, info.Name, st.Size(), st.ModTime().UnixNano(), time.Now().UnixNano()}
	if e = record(); e != nil {
		return info, e
	}
	info.Local = true
	return info, nil
}
func pack(ctx context.Context, items []Item) (string, error) {
	dir, e := os.MkdirTemp(root, "Share-")
	if e != nil {
		return "", e
	}
	success := false
	defer func() {
		if !success && online() {
			os.RemoveAll(dir)
		}
	}()
	var z *zip.Writer
	var f *os.File
	var used int64
	num := 0
	closePart := func() error {
		if z == nil {
			return nil
		}
		err := z.Close()
		ce := f.Close()
		z = nil
		if err != nil {
			return err
		}
		return ce
	}
	defer closePart()
	for _, i := range items {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !online() {
			return "", fmt.Errorf("目標已拔除")
		}
		if !safeDir(filepath.Join(root, i.S)) {
			continue
		}
		for _, name := range names[i.K] {
			src := filepath.Join(root, i.S, name)
			st, err := os.Lstat(src)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", err
			}
			if !st.Mode().IsRegular() {
				return "", fmt.Errorf("檔案類型錯誤")
			}
			cost := st.Size() + 2048
			if cost > 449990000 {
				return "", fmt.Errorf("單一原片超過分包上限")
			}
			if free() < cost+2e9 {
				return "", fmt.Errorf("空間不足")
			}
			if z == nil || used+cost > 449990000 {
				if e = closePart(); e != nil {
					return "", e
				}
				num++
				f, e = os.OpenFile(filepath.Join(dir, fmt.Sprintf("C4-%03d.zip", num)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if e != nil {
					return "", e
				}
				z = zip.NewWriter(f)
				used = 0
			}
			w, err := z.CreateHeader(&zip.FileHeader{Name: i.S + "/" + name, Method: zip.Store})
			if err != nil {
				return "", err
			}
			in, err := os.Open(src)
			if err != nil {
				return "", err
			}
			n, err := io.Copy(w, in)
			in.Close()
			if err != nil || n != st.Size() {
				return "", fmt.Errorf("匯出失敗")
			}
			used += cost
			break
		}
	}
	if num == 0 {
		return "", fmt.Errorf("沒有已下載的選取檔案")
	}
	if e = closePart(); e != nil {
		return "", e
	}
	success = true
	return dir, nil
}
func run(ctx context.Context, op string, x struct {
	Items   []Item
	Offset  int
	Route   string
	Options Settings
	AI      analysisPrefs
}) (any, error) {
	if strings.HasPrefix(op, "ai-") {
		return centerApi(op, x.Items, x.AI)
	}
	switch op {
	case "transport":
		return link(ctx, x.Route)
	case "phone-list", "phone-start", "phone-stop":
		return mobileControl(op, x.Route)
	case "login-status":
		return installed(), nil
	case "login-on", "login-off":
		bin, e := os.Executable()
		if e != nil {
			return nil, e
		}
		if e = setLogin(op == "login-on", bin); e != nil {
			return nil, e
		}
		return installed(), nil
	case "vault":
		return screen(), nil
	case "choose", "options", "pause":
		if op == "pause" {
			mu.Lock()
			if cancel != nil {
				cancel()
			}
			mu.Unlock()
			job.Lock()
		} else if !job.TryLock() {
			return nil, fmt.Errorf("請先暫停備份，再變更設定")
		}
		defer job.Unlock()
		a := config()
		if op == "choose" {
			dir, e := chooser()
			if e != nil {
				return nil, e
			}
			a, e = folder(dir)
			if e != nil {
				return nil, e
			}
		} else if op == "pause" {
			a.Auto = false
		} else {
			a.GB = x.Options.GB
			a.Rate = x.Options.Rate
			a.TransferRate = x.Options.TransferRate
			a.FixedTransfer = x.Options.FixedTransfer
			a.Drive = x.Options.Drive
			a.Auto = x.Options.Auto
			a.Loop = x.Options.Loop
			a.Kinds = x.Options.Kinds
		}
		if e := apply(a); e != nil {
			return nil, e
		}
		return screen(), nil

	case "list":
		if x.Offset < 0 {
			return nil, fmt.Errorf("頁碼無效")
		}
		path := fmt.Sprintf("dashcam/routes?offset=%d&limit=20&segment_limit=120&sort=desc", x.Offset)
		if x.Route != "" {
			if !valid.MatchString(x.Route + "--1") {
				return nil, fmt.Errorf("行程無效")
			}
			path = fmt.Sprintf("dashcam/segments/%s?offset=%d&limit=300&sort=desc", x.Route, x.Offset)
		}
		var v map[string]any
		e := read(ctx, path, &v)
		return v, e
	case "park":
		return true, park(ctx)
	case "progress":
		mu.Lock()
		p := state
		mu.Unlock()
		if online() {
			p.Free = free()
		}
		return p, nil
	case "stop":
		mu.Lock()
		if cancel != nil {
			cancel()
		}
		mu.Unlock()
		return true, nil
	case "open":
		if !online() {
			return nil, fmt.Errorf("裝置未連線")
		}
		return true, exec.Command("/usr/bin/open", config().Path).Run()
	case "quit":
		ana.Lock()
		if killAnalysis != nil {
			killAnalysis()
		}
		ana.Unlock()
		mu.Lock()
		if cancel != nil {
			cancel()
		}
		mu.Unlock()
		go func() { job.Lock(); time.Sleep(300 * time.Millisecond); os.Exit(0) }()
		return true, nil
	}
	if len(x.Items) < 1 {
		return nil, fmt.Errorf("未選取檔案")
	}
	for _, i := range x.Items {
		if !valid.MatchString(i.S) || names[i.K] == nil {
			return nil, fmt.Errorf("無效片段")
		}
	}
	if op == "check" {
		return x.Items[0].inspect(ctx)
	}
	if !job.TryLock() {
		return nil, fmt.Errorf("另一項作業執行中")
	}
	defer job.Unlock()
	c, end := context.WithCancel(ctx)
	defer end()
	mu.Lock()
	cancel = end
	state = Progress{}
	mu.Unlock()
	if op == "get" {
		return transfer(c, x.Items[0])
	}
	if op == "pack" {
		if !online() {
			return nil, fmt.Errorf("裝置未連線")
		}
		if e := park(c); e != nil {
			return nil, e
		}
		dir, e := pack(c, x.Items)
		if e == nil {
			exec.Command("/usr/bin/open", dir).Run()
		}
		return dir, e
	}
	return nil, fmt.Errorf("無效動作")
}
func main() {
	quiet := silent(os.Args[1:])
	if quiet && !installed() {
		return
	}
	home, _ := os.UserHomeDir()
	storage := filepath.Join(home, "Library", "Application Support", "C4Vault")
	if e := os.MkdirAll(storage, 0700); e != nil {
		return
	}
	guard, e := os.OpenFile(filepath.Join(storage, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return
	}
	defer guard.Close()
	if syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if quiet {
			return
		}
		b, _ := os.ReadFile(filepath.Join(storage, "address"))
		if regexp.MustCompile("^http://127[.]0[.]0[.]1:[0-9]+/[0-9a-f]{48}/$").Match(b) {
			exec.Command("/usr/bin/open", string(b)).Run()
		}
		return
	}
	if e := initDisk(); e != nil {
		fmt.Println(e)
		if quiet {
			return
		}
		exec.Command("/usr/bin/osascript", "-e", `display alert "C4 Vault" message "無法載入儲存設定。請檢查影片資料夾及 App 權限。"`).Run()
		return
	}
	startCenter()
	go worker()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return
	}
	host := l.Addr().String()
	var key [24]byte
	rand.Read(key[:])
	token := fmt.Sprintf("%x", key)
	origin := "http://" + host
	var last atomic.Int64
	last.Store(time.Now().Unix())
	go func() {
		for range time.Tick(30 * time.Second) {
			if time.Now().Unix()-last.Load() > 600 && !quiet && !phoneLive() && !config().Auto && !info().Options.Auto && !info().Busy && job.TryLock() {
				os.Exit(0)
			}
		}
	}()
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.Host != host || !strings.HasPrefix(r.URL.Path, "/"+token+"/") {
			http.NotFound(w, r)
			return
		}
		last.Store(time.Now().Unix())
		op := strings.TrimPrefix(r.URL.Path, "/"+token+"/")
		if op == "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, page)
			return
		}
		if r.Method != "POST" || r.Header.Get("Origin") != origin || r.Header.Get("X-Vault") != "1" {
			http.Error(w, "Forbidden", 403)
			return
		}
		var x struct {
			Items   []Item
			Offset  int
			Route   string
			Options Settings
			AI      analysisPrefs
		}
		if json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&x) != nil {
			http.Error(w, "Bad request", 400)
			return
		}
		v, e := run(r.Context(), op, x)
		w.Header().Set("Content-Type", "application/json")
		if e != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
			return
		}
		json.NewEncoder(w).Encode(v)
	})
	url := origin + "/" + token + "/"
	os.WriteFile(filepath.Join(storage, "address"), []byte(url), 0600)
	if !quiet {
		fmt.Println(url)
		exec.Command("/usr/bin/open", url).Run()
	}
	http.Serve(l, nil)
}
