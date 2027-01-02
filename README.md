# C4 Vault 1.11.1

新增 sensor-inventory.csv 和 track-gaps.csv，列出候選訊號與左右及前方目標中斷時間。切入風險和中斷事件會加入原有影片擷取佇列。原有報告不會自動重跑，請在本機分析中心重新分析需要的片段。封包長度僅供初篩，尚未驗證 IONIQ 5 原廠物件格式。

Mac mini M4 透過 USB-C 網路從 C4 自動備份行車資料。Windows 分析站可以接續分析同一顆隨身碟。此版本為實驗性測試版，請停妥後進行設定。

## 安裝

- [Mac arm64](dist/C4-Vault-1.11.1-Mac-arm64.zip) 使用臨時簽章，未經 Apple 公證。
- [Windows x64](dist/C4-Vault-1.11.1-Windows-x64.zip) 只分析已下載的檔案，程式未簽章。
- [安裝包校驗值](dist/SHA256SUMS) 與 [完整操作說明](guide.txt)。

## 1.11 側窗分析

[桌面設定示範](docs/vsm-windows.png) · [手機行程包示範](docs/vsm-phone.png)。畫面使用合成資料。

1. 停妥後，在支援 DM 側窗辨識的 Carrot Web 版本開啟「保存 DM 影片」。請先確認乘員同意和 C4 的資料分享設定。在 Mac「自動備份」勾選 DM、rlog 並儲存，至少備份一段含 `dcamera.hevc` 的行程。前視、廣角可以一起保留。
2. 停止備份與分析，退出 JetLink。到 Mac 或 Windows 的「本機分析中心」安裝引擎，按「校正左右側窗」。依車身實際左右圈出玻璃內緣，排除車內及乘員。按「預覽遮罩」，核對兩側後儲存範圍。
3. 在使用的每一台電腦勾選「VSM 側窗分析」、「自動分析新片段」並按「儲存分析設定」。按「接續未完成片段」可立即處理。兩端共用所選目錄的 `C4-Analysis/VSM-windows.json`。請勿讓其他版本或設定不同的分析器同時處理該目錄。
4. 從「開啟行程包資料夾」或已配對的 Mac 手機頁下載。每趟自動合併，單包上限 450,000,000 位元組。解壓後開啟 `index.html`，點入片段的「VSM 側窗覆核」查看事件時間及短片。

- **遮罩與辨識**　預設關閉。VSM 只把圈選後的 DM 左右窗放進回放和分享短片，額外執行正面人臉遮蔽。完整車內原片仍保留在備份磁碟。乘員移動、反射、側臉或鏡頭移位都可能露出個資，請逐片檢查後再分享。完整 DM 回放為另一個互斥選項。
- **追蹤與比對**　V-ASM 離線計算側窗鄰車分數，YOLOX 另畫框並在每段的左右側各自追蹤。記錄框面積增大、原廠盲點提示空窗及雙向不一致候選。只在 DM 對時且有獨立原廠來源時判讀盲點，無法證明實際車距、雷達漏判或行車安全。
- **異常短片**　事件前 3 秒至結束後 4 秒，受片段長度限制。交疊時段共用短片，獨立於一般六支短片的額度。ZIP 包含 `vsm-samples.csv`、`vsm-tracks.csv`、`vsm-events.csv` 與事件短片。缺少 DM 時仍分析日誌，不會用完整車內畫面替代。
- **模型來源**　[StarPilot V-ASM 模型](https://github.com/StarPilotHQ/StarPilot/blob/b945d4c021c48e851fd21dcbff50492036f28bf1/starpilot/assets/vision_models/v_asm_model.onnx) 及 OpenCV Zoo YOLOX。隨附 [StarPilot 授權](engine/StarPilot-LICENSE.txt)、[vasm-op 授權](engine/vasm-op-LICENSE.txt) 與 [YOLOX 授權](engine/YOLOX-LICENSE.txt)。

## 備份與傳輸

- Mac 和配對手機可分開設定 JetLink 推論與純傳輸限速。前者維持 1 至 5 MB/s，後者為 1 至 20 MB/s，預設上限 10 MB/s。動態調速從最高 5 MB/s 開始，依連線回應及寫入表現升降。確認健康狀態異常時暫停行車傳輸。
- 自動備份會在首次下載前記住行程清單。重新登入 Mac 並接回原磁碟後，依 C4 可用清單核對舊行程和缺檔，交替處理新舊行程。若個別檔案只下載一部分，會重新下載該檔。已循環淘汰的片段不會拉回。
- 補傳期間保留片段標記，兩端分析器都會等待該段完成。開啟自動分析後，已完成且來源與設定相符者略過，中斷的片段重新分析。每趟分析包最多 450 MB，超過自動分包。
- [手機設定畫面](docs/phone-settings.png) 和 [手機下載畫面](docs/trips.png) 使用示範資料。

## 建置與測試

使用 Go 1.24.4。專案根目錄為 Mac 端，win 子目錄是 Windows 端的獨立 Go 模組，engine 為共用 Python 分析引擎。執行 `./build.sh` 產出兩個平台的程式及引擎資料夾，再用 Python 3.12 執行 `python3 packaging/archives.py` 產生 ZIP 與 SHA-256 清單。Mac 需提供系統 codesign 或 rcodesign 來簽署本機建立的應用程式。

執行 go test ./... 及 go test -race ./... 檢查主要行為。原始行車紀錄不隨專案發佈。若有自己可使用的測試素材，設定 C4_SAMPLE 指向 rlog.zst 絕對路徑，C4_PY 指向安裝了引擎相依套件的 Python，C4_LEGACY_ZIP 指向包含關鍵短片的舊版單段分享包。設定 C4_LARGE=1 啟用實際超過 450 MB 的測試。備份測試需要暫存磁碟預留 3 GB 以上。瀏覽器模擬以 Playwright 和 Chromium 執行 phoneui.py、uitest.py。

引擎環境中可執行 `python -I -B -X utf8 tests/test_vsm.py` 測試合成的車況與 HEVC。選用的 `C4_VEHICLE_TEST_IMAGE` 測試以 Ultralytics 的 bus.jpg 為輸入，不隨專案散布。安裝 Go 後可執行 `python -I -B -X utf8 tests/native_smoke.py` 測試本機預覽、校正、打包與接續。詳細結果見[驗證範圍](docs/validation.md)。

新版本沒有變更 C4 的車輛控制或模型設定。軟體測試不代表已驗證實車行車負載、突然斷電或磁碟損毀復原。
