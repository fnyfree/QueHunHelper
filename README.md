# ⚡ QueHunHelper — 雀魂（Mahjong Soul）日麻多引擎对局分析助手

**QueHunHelper** 是一款面向雀魂（Mahjong Soul / Majsoul / じゃんたま）网页端的本地 **Riichi Mahjong（日本立直麻将 / MJ）** 多引擎对局分析与实时指导助手，采用 **独立内置浏览器 + CDP 协议层捕获 + 流密码实时解密 + 6 引擎并行委员会（含 MJAI 协议引擎）+ 悬浮 HUD / Web 管理台** 架构。

无需安装任何浏览器扩展（如油猴、Header Editor），不锁死游戏窗口分辨率，实时计算并展示最优切牌、鸣牌收益、三家危险度与战绩收支账本。

> 日常操作、HUD 字段解读与安全软件排障请见 [使用说明.md](使用说明.md)。

---

## 快速开始（绿色免安装版）

1. 前往仓库右侧 **Releases** 下载最新的 `QueHunHelper-win64.zip`（或进入 **Actions → Build & Release (Windows) → Run workflow** 一键云端构建）。
2. 解压到本地目录后，直接双击 **`启动.bat`** 即可打开独立雀魂窗口并加载悬浮 HUD。

> **环境要求**：Windows 10/11 + 已安装 Chrome 或 Edge 浏览器（**无需安装 Go 或 Rust**，压缩包内置 5 引擎开箱即用）。

---

## 核心特性

- **协议级无感接入**
  - 拉起独立的 Chrome/Edge 隔离窗口（登录态保存在本地 `browser-profile/`，首次登录后持久免登，关闭浏览器自动回收后台服务与全部子进程）。
  - 通过 CDP 监听主页面与 Web Worker 的 WebSocket 帧，内置流密码密钥求解器（`xkeys.json` 为流密码密文长度→密钥字节映射缓存表）与 `//go:embed` 内嵌 `liqi.json` 动态解码兜底。
- **6 引擎并行委员会融合**
  - 并行调度神经网络外部引擎（`Mortal` ONNX、`Akagi`）、独立搜索子进程（`search`）、在线/离线自学习引擎（`learner`）及内置牌效/防守引擎（`heuristic`、`greedy`）。
  - 自动按四麻 / 三麻规则路由引擎（`mortal` 仅在四麻参与投票，`akagi` 四麻/三麻全覆盖），单引擎超时隔离、崩溃自动降级。
- **断线重连自动恢复**
  - 对局中途断线重连时，自动解析游戏客户端重连产生的 `ResSyncGame` / `ResEnterGame` 快照与动作历史，无缝重建手牌、副露、牌河、宝牌与立直状态。
- **游戏内悬浮 HUD + 本机 HTTPS 管理后台**
  - 右上角可拖拽悬浮面板，实时展示向听、Top-5 候选对比、鸣牌收益、三家危险度与壁牌安牌雷达、战绩收支账本。
  - 本机 HTTPS 管理台（`https://127.0.0.1:12121/admin`）提供统计曲线、引擎权重热调、自学习状态、指导建议记录与告警日志。
- **安全与隐私默认设计**
  - 默认仅监听 `127.0.0.1`，登录令牌、密码等敏感帧自动拦截不落盘。

---

## 快捷键速查

| 快捷键 | 功能 |
| :--- | :--- |
| `Alt + Q` | 折叠 / 展开右上角悬浮面板 |
| `Alt + H` | 展开 / 收起战绩收支账本抽屉 |

---

## 6 引擎委员会成员

| 引擎名 | 类型 | 默认权重 | 适用规则 | 说明 |
| :--- | :--- | :---: | :---: | :--- |
| `mortal` | Rust ONNX 外部子进程 | `2.8` | 四麻 | 可选扩展：将 `mortal-onnx.exe`、`onnxruntime.dll` 与 `models\mortal-s42.onnx` 放入 `engine-bin\` 即可启用 |
| `search` | Go 独立搜索子进程 | `2.0` | 四麻 / 三麻 | `engine/searchengine` 深度牌效、打点与攻防风险综合评估 |
| `akagi` | Rust MJAI 外部子进程 | `1.8` | 四麻 / 三麻 | `akagi-mjai-bot` 封装，支持四麻与三麻统一 MJAI 推理（Release 包已内置） |
| `learner` | 内置自学习引擎 | `1.2` | 四麻 / 三麻 | TD 策略梯度在线/离线自学习（持久化至 `learned_model.json`） |
| `heuristic` | 内置启发式引擎 | `1.0` | 四麻 / 三麻 | 调用 `util/` 计算向听、进张、期望打点与三家放铳风险 |
| `greedy` | 内置贪心引擎 | `0.5` | 四麻 / 三麻 | 极速牌效基准成员 |

---

<details>
<summary>🛠️ 从源码自行构建与开发测试（开发者可选）</summary>

### 1. 环境准备
- **必需**：Windows 10/11、Go `1.25+`、已安装 Chrome 或 Edge 浏览器。
- **可选（启用外部神经网络引擎）**：Rust 工具链（`cargo` / `rustc`）；启用 `mortal` 另需 Python 3.12（编译期）、`onnxruntime.dll` 与 `mortal-s42.onnx`。

### 2. 准备配置文件
```powershell
Copy-Item config.example.json config.json
```

### 3. 编译 Go 主程序与搜索引擎
```powershell
mkdir -Force engine-bin | Out-Null
go build -trimpath -ldflags="-s -w" -o "engine-bin\search-wrapper.exe" .\engine\searchengine
go build -trimpath -ldflags="-s -w" -o quehun.exe ./src
```
或直接双击 `启动.bat` 自动完成增量编译并启动（仅内置 4 引擎）。

### 4. （可选）编译 Rust 外部引擎
```powershell
# Akagi 引擎（四麻 / 三麻）
Push-Location tools\akagi-mjai-bot
cargo build --release
Copy-Item target\release\akagi-bot.exe ..\..\engine-bin\akagi-bot.exe -Force
Pop-Location

# Mortal ONNX 引擎（四麻，运行需同目录提供 onnxruntime.dll 与 models\mortal-s42.onnx）
Push-Location tools\mortal-onnx-bot
cargo build --release
Copy-Item target\release\mortal-onnx.exe ..\..\engine-bin\mortal-onnx.exe -Force
Pop-Location
```

### 5. 静态检查与单元测试
```powershell
go vet ./...
go test -count=1 ./engine/... ./platform/... ./util/...
go test -count=1 ./src -skip "TestSixEngineCommitteeReplayRealLog|TestRealGamedataLogsSmokeIfPresent"
```

### 6. 目录结构与环境变量
- `src/`（主程序、CDP 捕获、HUD、管理台）、`engine/`（委员会与搜索）、`platform/`（Proto 定义与工具）、`util/`（向听/役种/打点/危险度）、`tools/`（Rust 外部引擎包装）。
- `QH_NO_PAUSE=1`：异常退出时不等待终端按键。
- `QH_SEARCH_BIN` / `QH_AKOCHAN_BIN` / `QH_MJAI_BIN`：可选覆盖外部搜索引擎或 MJAI 引擎二进制路径。

</details>

---

## 开源致谢与许可

- 本项目主体及 `util/` 基础牌效、向听、役种与打点计算库演进自 [EndlessCheng/mahjong-helper](https://github.com/EndlessCheng/mahjong-helper)，遵循 **MIT License**（见根目录 [LICENSE](LICENSE)）。
- `tools/akagi-mjai-bot` 及 `third_party/Akagi`（含上游 `native_bot/weights/akagi4p.safetensors`、`akagi3p.safetensors`）基于 [shinkuan/Akagi](https://github.com/shinkuan/Akagi)，遵循 **Apache-2.0 License**（见 [third_party/Akagi/LICENSE](third_party/Akagi/LICENSE) 与 [third_party/Akagi/NOTICE](third_party/Akagi/NOTICE)）。
- `tools/mortal-onnx-bot` 及 `third_party/Mortal/libriichi` 基于 [Equim-chan/Mortal](https://github.com/Equim-chan/Mortal)，遵循 **AGPL-3.0-or-later**（见 [third_party/Mortal/LICENSE](third_party/Mortal/LICENSE)）。若对外分发编译后的 `mortal-onnx` 二进制文件，需按 AGPL-3.0 条款同时提供对应源码。
- 本项目仅供个人学习与麻将牌效研究使用。

---

> ⭐ 如果 **QueHunHelper** 帮你在牌桌上顺顺利利听牌、稳稳避铳上分，觉得好用的话，麻烦顺手点亮右上角的小星星 **Star** 支持一下呀～你的每一颗 Star 都是继续更新打磨的满满动力，祝你把把自摸、役满常来 ✨
