# XBond 客戶端開發約定

項目狀態：目前處於開發階段，唔需要做舊版本兼容處理。

## 專案與入口

本倉庫是 XBond 客戶端；Cloud 控制面在另一個倉庫。跨倉庫引用單向：本倉庫的文檔與腳本不引用組織的私有倉庫（密鑰備份、組織自動化等），私有倉庫可引用本倉庫。本倉庫使用 pnpm、Go 及 Rust，命令以根目錄 `package.json` 為準。

- `cmd/xbond/`：單一二進位的 CLI；`daemon` 子命令本機前景運行，`daemon install|uninstall|start|stop|restart|status` 管理服務註冊（`--scope user`／`system`）。`internal/daemon/`：本機服務與 LocalAPI；`internal/daemon/service/`：平台託管（systemd --user／LaunchAgent／HKCU Run；機器級：Windows SCM 服務、macOS LaunchDaemon）。
- `internal/engine/`：雙核心（mihomo v1.19.33 主核心跑 Clash YAML，sing-box v1.13.21 副核心跑 sing-box JSON，同一時間僅一個，引用包模式）；`internal/sub/`：訂閱與配置；`internal/platform/`：資料位置與系統代理；`internal/diag/`：診斷與脫敏。
- `src-tauri/`：Tauri 殼（crate `xbond-app`），桌面與移動共用——桌面能力（托盤、單實例、自啟、快捷鍵、更新器）由 `desktop` feature 門控，移動面註冊 `xbond`／`opener`／`deep-link` 插件；`plugins/xbond/`：移動原生能力插件（Kotlin 服務與更新、Swift 橋與 PacketTunnel 源，gomobile AAR／XCFramework 產物落其 `libs`／`Frameworks`）；`src-tauri/gen/`：`tauri android init`／`ios init` 生成工程（提交，手改清單見移動規格）；`apps/dashboard/`：Web、桌面與移動共用的前端入口及靜態資源；`mobile/` 保留 gomobile 公開入口。
- `packages/client/`：無 React 的控制器、配置及傳輸；`packages/client-ui/`：React 19、React Router、Jotai、Tailwind CSS v4 + shadcn/ui（組件在 `src/components/ui/`，由 `packages/client-ui/components.json` 管理，在根目錄執行 `pnpm ui:add <component>` 添加）共用畫面。
- `scripts/`：`dev/` 管理開發工具，`check/` 執行工程檢查，`release/` 建置、簽署及驗證發佈產物。

新增宿主、共享能力或跨倉庫契約時，讀 [用戶端體系](docs/architecture/client-system.md)。依賴方向為 apps → client-ui → client；跨 package 走已宣告的 exports，宿主啟動探測留在 client 外。執行 `pnpm check:architecture` 驗證方向與依賴宣告。

## Code-first 入口

修復、功能、重構、UI、審查及發佈任務，按 [開發管線](docs/specs/dev-pipeline.md) 的入口路由選擇流程。小改不必先寫 spec、plan 或票；以可審查的程式碼、行為測試與實際運行結果交付。未完結的功能或跨會話工作才需要任務記錄。規格表達承諾，程式碼表達實作；兩者衝突時查明原因，不以現有 bug 改寫驗收要求。

先讀相關現有程式碼及測試，沿用既有接口與模組邊界。結構探索使用已安裝的 `codebase-memory` skill，檢查索引覆蓋；未覆蓋、過期或工具不可用時直接讀取來源，並說明限制。

## 開發與驗證

- shadcn 更新現有原語前先跑 `pnpm ui:add <component> --dry-run` 和 `--diff`，合併既有的主題變體。新組件使用 `@/lib/utils` 的 `cn()`，保留 XBond 自訂 Tailwind 字級的合併規則。

- 安裝用 `pnpm setup`，平台依賴按 [開發環境](docs/dev-env.md) 選 `setup:*`。Node ≥ 24，直接執行 TypeScript。版本以 `package.json`、`go.mod`、`src-tauri/Cargo.toml` 為準。
- Web：`pnpm dev`（預設 3000）；`pnpm check` 一次跑 typecheck、lint（含架構檢查）、format、test；交付前另跑 `pnpm build`；`pnpm test:watch` 進入 watch 迴圈。
- Go：`pnpm cli:run [args]` 執行 CLI，`pnpm cli:run daemon` 前景運行。用 `pnpm cli:test ./internal/sub -run TestX` 選測試。 `pnpm cli:check` 執行 gofmt 檢查、vet、test 及 build。Build tags 由 `scripts/dev/go.ts` 管理。
- daemon 生命週期（契約見 [daemon-runtime 規格](docs/specs/daemon-runtime.md)）：`xbond daemon install`（`--scope user` 默認；`--scope system` 經原生提權安裝機器級特權隧道宿主——Windows SCM／macOS LaunchDaemon，UAC／osascript 拒絕即如實報告）把受監督的 daemon 註冊到平台 supervisor，`daemon stop` 經 LocalAPI shutdown 端點優雅退出並等待確認。CLI 不 spawn daemon、不隱式註冊：未安裝且未運行時報錯並給出指引。TUN 接管分層委託：普通權限的用戶會話 daemon 把 TUN 下發給機器級服務執行，能力門驗證「本進程提升或委託通道可達」，註冊狀態不算數。同一資料目錄由實例鎖保證單一 daemon。`xbond run --config <file>` 前台運行獨立核心，與 daemon 的接管資源互斥、衝突即報錯，不觸碰 daemon 發現文件與狀態。
- 桌面：`pnpm dev:desktop` 會自動起 Vite（127.0.0.1:1420）。`pnpm check:desktop` 檢查 Rust 格式及編譯，`pnpm build:desktop` 編譯本機桌面執行檔。
- 移動端：`pnpm dev:android`／`pnpm dev:ios` 啟動 Tauri 開發流程，`pnpm android:install` 將獨立 debug APK 安裝至裝置。原生工具鏈、Go 綁定及裝置驗證見[開發環境](docs/dev-env.md)。
- 格式：`pnpm exec oxfmt --check <本次檔案>`；`git diff --check`。可選 `pnpm hooks:install` 安裝 lefthook，pre-commit 跑 oxfmt 與 oxlint，commit-msg 跑提交訊息政策檢查。
- 門禁：PR 到 `main` 必須通過 CI 的 `Policy`、`Web`、`Go`；`Policy` 檢查 conventional 標題、允許的 type／scope、英文描述及 base／head 分支關係。發佈 preflight 另檢查 Tag 是否在 `main` first-parent，以及各語言更新說明是否齊全。
- 封裝、發佈及 CI 變更以 [建置入口與產物](docs/release.md#建置入口與產物) 為準。把可本機執行的建置與驗收放進倉庫命令，CI 準備環境並呼叫同一入口。
- 按 [驗證矩陣](docs/agents/verification.md) 選最窄檢查；只報實際執行結果。沒有在目標平台驗證的能力，保留待驗證狀態。

## 實作規則

- 最簡單的正確實作；有第二個真實用途才抽象。避免轉發包裝、無用註解、覆蓋率專用測試及投機設計。
- TypeScript 避免 `any` 和無必要斷言。Go 檢查錯誤；核心狀態不以吞錯或靜默回退偽裝成功。
- 新增或修復可觀測行為時，以失敗場景、行為測試或可重現命令證明；不為純格式或文案修改加測試。
- 沿用 build tags、平台檔案及現有依賴。修改契約時核對 Go、LocalAPI、Web、Tauri／原生端的相關消費者。
- 不覆寫已有未提交改動，不整倉格式化，不把未完成介面或模擬資料當作已交付能力。
- 訂閱、控制器憑證、LocalAPI token 及診斷原始資料不進提交、日誌或截圖。
- 啟停本機服務、改系統代理／TUN 或執行真實網絡測試前說明影響；使用獲授權的測試環境並還原設定。
- 遠端 GitHub 操作（PR、review、merge、workflow dispatch、release）以 `xbond-automation[bot]` 身份執行，不以個人帳號操作；`Policy` 會拒絕其他 PR 作者及帶 hydrz 作者／committer 的提交。分支、提交與版本按 [分支與版本政策](docs/specs/branch-and-release-policy.md)：`main` 是唯一長期分支，功能與修復從 `main` 開短命分支，經 PR squash 合入；`chore(release): X.Y.Z` 發布提交即里程碑邊界。提交與 PR 標題用 conventional 前綴加英文描述；版本採嚴格 SemVer，只支援最新穩定版，Tag 只從 `main` 建立。本機建置／封裝可執行；合併、公開發佈、轉交產物與變更遠端資源須有本次任務或既有授權。

## 產品與介面

產品能力與用戶旅程讀 [PRODUCT.md](PRODUCT.md)；UI 變更另讀 [DESIGN.md](DESIGN.md) 及對應程式碼／現有截圖。UI 工作使用已安裝的 Impeccable，遵守其上下文載入與有界視覺驗證流程；一般操作介面採 Operate 模式。介面任務的具體要求見 [UI 分支](docs/specs/dev-pipeline.md#ui-分支)。

未知、未連線、操作失敗與成功是不同事實；核心運行、流量接管及外部連通不得合併為無依據的成功。設計目標與已驗證能力分開記錄。

## Agent skills

### Issue tracker

本地 Markdown 任務記錄位於 `docs/tasks/`，GitHub Issues 不作任務載體。見 [任務載體](docs/agents/issue-tracker.md)。

### Triage labels

五個預設角色寫在任務的 `分診：` 行，與施工狀態分開。見 [分診詞彙](docs/agents/triage-labels.md)。

### Domain docs

單上下文：根 [GLOSSARY.md](GLOSSARY.md) 是詞彙表，`docs/adr/` 保存決策。載入規則見 [領域文件](docs/agents/domain.md)。

## 回覆用語

對話回覆跟隨用戶的語言與用詞，像同事討論一樣寫：先說結論再給依據，短句、動詞優先。技術詞沿用社群通行譯法（收窄、提交、復現這類）；英文概念直譯出來的自創詞換成日常說法（如「觸面」應說「牽扯的文件」）。表格與分級標題留給用戶明確要文檔的場合，日常回覆按聊天節奏分段。規格與文檔本身仍按「文件約定」寫，不受本節影響。

## 文件約定

`AGENTS.md` 是跨工具的規則入口；工具專屬 adapter 不作第二份事實來源。工作流與指令維護在本文及指向的文件，避免複製整份第三方 skill。

文件採繁體中文，技術名稱保留原名。主 `README.md` 用英文；`README.<locale>.md` 是翻譯，內容變更先改英文基準。Markdown 段落不硬換行（`proseWrap: "never"`）；import 排序交給 Oxfmt。長期行為用 [規格格式](docs/specs/spec-format.md)，進度與證據用 [任務記錄](docs/tasks/README.md)。規則變更須檢查入口、連結、命令與完成條件是否一致。

更新說明（`docs/releases/<version>/<locale>.md`）寫給終端用戶看：用白話短句寫用戶能直接感知的結果（1–5 條，相關改動合併），省略實作機制、內部術語、設定鍵名與根因細節；撰寫規範與範例見 [更新說明](docs/specs/branch-and-release-policy.md#更新說明)。
