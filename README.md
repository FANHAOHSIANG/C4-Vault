# C4 Vault 1.10.0

Mac mini M4 透過 USB-C 網路從 C4 自動備份行車資料。Windows 分析站可以接續分析同一顆隨身碟。此版本為實驗性測試版，請停妥後進行設定。

## 安裝

- [Mac arm64](dist/C4-Vault-1.10.0-Mac-arm64.zip) 使用臨時簽章，未經 Apple 公證。
- [Windows x64](dist/C4-Vault-1.10.0-Windows-x64.zip) 只分析已下載的檔案，程式未簽章。
- [安裝包校驗值](dist/SHA256SUMS) 與 [完整操作說明](guide.txt)。

## 新功能

- Mac 和配對手機可分開設定 JetLink 推論與純傳輸限速。前者維持 1 至 5 MB/s，後者為 1 至 20 MB/s，預設上限 10 MB/s。動態調速從最高 5 MB/s 開始，依連線回應及寫入表現升降。確認健康狀態異常時暫停行車傳輸。
- 自動備份會在首次下載前記住行程清單。重新登入 Mac 並接回原磁碟後，依 C4 可用清單核對舊行程和缺檔，交替處理新舊行程。若個別檔案只下載一部分，會重新下載該檔。已循環淘汰的片段不會拉回。
- 補傳期間保留片段標記，兩端分析器都會等待該段完成。開啟自動分析後，已完成且來源與設定相符者略過，中斷的片段重新分析。每趟分析包最多 450 MB，超過自動分包。
- [手機設定畫面](docs/phone-settings.png) 和 [手機下載畫面](docs/trips.png) 使用示範資料。

## 建置與測試

使用 Go 1.24.4。專案根目錄為 Mac 端，win 子目錄是 Windows 端的獨立 Go 模組，engine 為共用 Python 分析引擎。執行 build.sh 產出兩個平台的程式及引擎資料夾。Mac 需提供系統 codesign 或 rcodesign 來簽署本機建立的應用程式。

執行 go test ./... 及 go test -race ./... 檢查主要行為。原始行車紀錄不隨專案發佈。若有自己可使用的測試素材，設定 C4_SAMPLE 指向 rlog.zst 絕對路徑，C4_PY 指向安裝了引擎相依套件的 Python，C4_LEGACY_ZIP 指向包含關鍵短片的舊版單段分享包。設定 C4_LARGE=1 啟用實際超過 450 MB 的測試。備份測試需要暫存磁碟預留 3 GB 以上。瀏覽器模擬以 Playwright 和 Chromium 執行 phoneui.py、uitest.py。

新版本沒有變更 C4 的車輛控制或模型設定。軟體測試不代表已驗證實車行車負載、突然斷電或磁碟損毀復原。
