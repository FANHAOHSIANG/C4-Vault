package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const agentName = "local.fan.c4vault.login"
const appBin = "/Applications/C4 Vault.app/Contents/MacOS/C4Vault"
const agentXML = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + agentName + `</string>
<key>ProgramArguments</key><array><string>` + appBin + `</string><string>--background</string></array>
<key>RunAtLoad</key><true/>
<key>LimitLoadToSessionType</key><string>Aqua</string>
<key>ProcessType</key><string>Background</string>
</dict></plist>
`

var loginMu sync.Mutex

func agentPath() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Library", "LaunchAgents", agentName+".plist")
}
func installed() bool {
	b, e := os.ReadFile(agentPath())
	return e == nil && bytes.Equal(b, []byte(agentXML))
}
func setLogin(enable bool, bin string) error {
	loginMu.Lock()
	defer loginMu.Unlock()
	path := agentPath()
	if enable && bin != appBin {
		return fmt.Errorf("請先將 App 放到「應用程式」，再從該處啟動 C4 Vault")
	}
	if _, e := os.Lstat(path); e == nil {
		if !installed() {
			return fmt.Errorf("已有不同內容的同名設定，未變更")
		}
		if enable {
			return nil
		}
		return os.Remove(path)
	} else if !os.IsNotExist(e) {
		return e
	}
	if !enable {
		return nil
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	_, e = f.WriteString(agentXML)
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		os.Remove(path)
	}
	return e
}
func silent(args []string) bool {
	for _, v := range args {
		if v == "--background" {
			return true
		}
	}
	return false
}
