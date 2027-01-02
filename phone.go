package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed phone.html
var phonePage string

type pairing struct{ Address, Code, Fingerprint string }

var phoneLock sync.Mutex
var service *http.Server
var pairingInfo pairing

func phoneLive() bool { phoneLock.Lock(); defer phoneLock.Unlock(); return service != nil }
func networkIPs() []string {
	ips := []string{}
	ls, _ := net.Interfaces()
	for _, v := range ls {
		if v.Flags&net.FlagUp == 0 || !strings.HasPrefix(v.Name, "en") {
			continue
		}
		addrs, _ := v.Addrs()
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip.To4() != nil && ip.IsPrivate() && !strings.HasPrefix(ip.String(), "192.168.60.") {
				ips = append(ips, ip.String())
			}
		}
	}
	return ips
}
func mobileControl(op, addr string) (any, error) {
	phoneLock.Lock()
	defer phoneLock.Unlock()
	if op == "phone-list" {
		return map[string]any{"ips": networkIPs(), "pair": pairingInfo}, nil
	}
	if op == "phone-stop" {
		if service != nil {
			service.Close()
			service = nil
		}
		pairingInfo = pairing{}
		return true, nil
	}
	ok := false
	for _, ip := range networkIPs() {
		if ip == addr {
			ok = true
		}
	}
	if !ok {
		return nil, fmt.Errorf("請先連接與手機相同的私人網路")
	}
	if service != nil {
		return nil, fmt.Errorf("請先關閉舊連線")
	}
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return nil, e
	}
	n, e := rand.Int(rand.Reader, big.NewInt(10000000000))
	if e != nil {
		return nil, e
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "C4 Vault"}, IPAddresses: []net.IP{net.ParseIP(addr)}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(12 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	raw, e := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if e != nil {
		return nil, e
	}
	ln, e := net.Listen("tcp4", addr+":8746")
	if e != nil {
		return nil, e
	}
	host := ln.Addr().String()
	code := fmt.Sprintf("%010d", n)
	pairingInfo = pairing{"https://" + host, code, fmt.Sprintf("%X", sha256.Sum256(raw))}
	srv := &http.Server{Handler: mobileHandler(host, code), ReadTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second, WriteTimeout: 15 * time.Minute, MaxHeaderBytes: 8192}
	service = srv
	go srv.Serve(tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: key}}}))
	time.AfterFunc(12*time.Hour, func() {
		phoneLock.Lock()
		defer phoneLock.Unlock()
		if service == srv {
			service.Close()
			service = nil
			pairingInfo = pairing{}
		}
	})
	return pairingInfo, nil
}
func diskSlot(a Settings) string {
	if strings.HasPrefix(a.Path, "/Volumes/") {
		return "usb"
	}
	return "mac"
}
func destinations() map[string]Settings {
	a := config()
	d := map[string]Settings{diskSlot(a): a}
	for _, k := range []string{"mac", "usb"} {
		if _, ok := d[k]; !ok {
			var b Settings
			if loadJSON("slot-"+k+".json", &b) == nil && diskSlot(b) == k {
				d[k] = b
			}
		}
	}
	return d
}

type phoneChange struct {
	Slot, ID, Current   string
	GB                  int
	Loop, Auto, Confirm bool
	Rate, TransferRate  int
	FixedTransfer       bool
}

func changeDestination(x phoneChange) error {
	if !job.TryLock() {
		return fmt.Errorf("備份或分析中，請等目前工作完成再試")
	}
	defer job.Unlock()
	d := destinations()
	a, ok := d[x.Slot]
	if !ok || a.ID != x.ID || x.Current != config().ID || !present(a) {
		return fmt.Errorf("位置已變更或裝置不在，請重新整理")
	}
	if x.Loop && !x.Confirm {
		return fmt.Errorf("請先確認循環清除規則")
	}
	if x.Rate != 0 || x.TransferRate != 0 {
		if x.TransferRate < 1 || x.TransferRate > maxTransferRate || x.Rate < 1 || x.Rate > 5 {
			return fmt.Errorf("限速超出範圍")
		}
		a.Rate = x.Rate
		a.TransferRate = x.TransferRate
		a.FixedTransfer = x.FixedTransfer
	}
	a.GB = x.GB
	a.Loop = x.Loop
	a.Auto = x.Auto
	return apply(a)
}

type reportEntry struct {
	Segment string
	Time    int64
}

func readableReport(p string) bool {
	stamp := filepath.Join(p, "finished.txt")
	if !regular(stamp) {
		return false
	}
	st, e := os.Lstat(stamp)
	if e != nil || st.Size() > 4096 {
		return false
	}
	raw, e := os.ReadFile(stamp)
	fields := strings.SplitN(string(raw), "|", 4)
	if e != nil || len(fields) != 4 {
		return false
	}
	opts := info().Options
	if fields[1] == "true" && !opts.DM {
		return false
	}
	if fields[0] == "1.5" {
		return fields[1] == "true" || fields[1] == "false"
	}
	return opts.VSM && fields[1] == "false" && fields[0] == profile(config().Path, true)
}
func reports(a Settings) []reportEntry {
	out := []reportEntry{}
	root := filepath.Join(a.Path, "C4-Analysis")
	if !present(a) || !safeDir(root) {
		return out
	}
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		if !d.IsDir() || !valid.MatchString(d.Name()) {
			continue
		}
		p := filepath.Join(root, d.Name())
		if !readableReport(p) {
			continue
		}
		f, e := os.Lstat(filepath.Join(p, "Report.html"))
		if e == nil && f.Mode().IsRegular() {
			out = append(out, reportEntry{d.Name(), f.ModTime().Unix()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out
}

var movie = regexp.MustCompile(`^(?:vsm|clip)-[0-9]{2}-[0-9]+\.[0-9]s\.mp4$`)

func serveTrip(w http.ResponseWriter, r *http.Request) {
	s := strings.Split(r.URL.Path, "/")
	a := config()
	if len(s) != 6 || s[1] != "trip" || s[2] != a.ID || !present(a) {
		http.NotFound(w, r)
		return
	}
	path, ok := tripDownload(a.Path, s[3], s[4], s[5], info().Options.DM)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, e := os.Open(path)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() > tripLimit || !present(a) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+s[5]+`"`)
	http.ServeContent(w, r, s[5], st.ModTime(), f)
}
func serveReport(w http.ResponseWriter, r *http.Request) {
	s := strings.Split(r.URL.Path, "/")
	a := config()
	if len(s) != 5 || s[1] != "report" || s[2] != a.ID || !valid.MatchString(s[3]) || !present(a) {
		http.NotFound(w, r)
		return
	}
	root := filepath.Join(a.Path, "C4-Analysis")
	dir := filepath.Join(root, s[3])
	name := s[4]
	if !safeDir(root) || !safeDir(dir) || !readableReport(dir) {
		http.NotFound(w, r)
		return
	}
	switch {
	case name == "Report.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; media-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; sandbox allow-same-origin")
	case movie.MatchString(name) && (!strings.HasPrefix(name, "vsm-") || vsmPrefs()):
		w.Header().Set("Content-Type", "video/mp4")
	case name == "C4-Share.zip":
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+s[3]+`.zip"`)
	default:
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(dir, name)
	if !regular(path) {
		http.NotFound(w, r)
		return
	}
	f, e := os.Open(path)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, st.ModTime(), f)
}
func mobileHandler(host, code string) http.Handler {
	var m sync.Mutex
	tries := 0
	key := uid() + uid()
	expires := time.Now().Add(5 * time.Minute)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		deny := func() { http.Error(w, "拒絕存取", 403) }
		if r.Host != host {
			deny()
			return
		}
		if r.Method == "GET" && r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, phonePage)
			return
		}
		post := r.Method == "POST" && r.Header.Get("Origin") == "https://"+host && r.Header.Get("X-Vault") == "1"
		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		if post && r.URL.Path == "/pair" {
			m.Lock()
			defer m.Unlock()
			tries++
			b, _ := io.ReadAll(r.Body)
			if tries > 5 || time.Now().After(expires) || code == "" || string(b) != code {
				deny()
				return
			}
			code = ""
			http.SetCookie(w, &http.Cookie{Name: "__Host-Vault", Value: key, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
			w.WriteHeader(204)
			return
		}
		cookie, e := r.Cookie("__Host-Vault")
		if e != nil || cookie.Value != key {
			deny()
			return
		}
		if r.Method == "GET" {
			if strings.HasPrefix(r.URL.Path, "/trip/") {
				serveTrip(w, r)
			} else {
				serveReport(w, r)
			}
			return
		}
		if !post {
			deny()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/transport":
			var m struct{ Mode string }
			if json.NewDecoder(r.Body).Decode(&m) != nil {
				deny()
				return
			}
			v, e := link(r.Context(), m.Mode)
			if e != nil {
				json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
				return
			}
			json.NewEncoder(w).Encode(v)
		case "/save":
			var x phoneChange
			if json.NewDecoder(r.Body).Decode(&x) != nil {
				deny()
				return
			}
			if e := changeDestination(x); e != nil {
				json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
				return
			}
			io.WriteString(w, "{}")
		case "/merge":
			id, err := io.ReadAll(r.Body)
			if err != nil || string(id) != config().ID || !online() {
				json.NewEncoder(w).Encode(map[string]string{"error": "儲存位置已變更或離線，請重新整理"})
				return
			}
			if err := begin("merge", nil); err != nil {
				json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			io.WriteString(w, "{}")
		case "/status":
			v := screen()
			slots := map[string]any{}
			for k, d := range destinations() {
				slots[k] = map[string]any{"ID": d.ID, "GB": d.GB, "Loop": d.Loop, "Auto": d.Auto, "Online": present(d), "Drive": d.Drive, "Rate": d.Rate, "TransferRate": d.TransferRate, "FixedTransfer": d.FixedTransfer}
			}
			trips := []tripListing{}
			if v.Online {
				trips = listTrips(v.Config.Path, info().Options.DM)
			}
			json.NewEncoder(w).Encode(map[string]any{"trips": trips, "speed": v.Speed, "recovery": v.Recovery, "activeBackup": v.Active, "slots": slots, "active": diskSlot(v.Config), "id": v.Config.ID, "used": v.Used, "busy": info().Busy, "reports": reports(v.Config)})
		default:
			deny()
		}
	})
}
