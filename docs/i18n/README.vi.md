<div align="center">

<img src="../../web/public/logo.svg" width="84" alt="ARTEX logo" />

# ARTEX

[English](../../README.md) · [Bahasa Indonesia](README.id.md) · [Deutsch](README.de.md) · [简体中文](README.zh-CN.md) · [Tiếng Việt](README.vi.md)

**Kiểm thử xâm nhập tự hành self-hosted kèm đầy đủ bằng chứng xác thực.**

Hệ thống bảo mật tấn công đa tác tử (multi-agent) viết bằng Go. Planner chia mục tiêu thành các
intent cụ thể, các worker cô lập chạy công cụ thực tế và bộ xác minh tất định, còn mọi finding đều
gắn chặt với asset và HTTP traffic đã ghi nhận để chứng minh.

[![Release](https://badgen.net/github/release/konanguyen/ARTEX?label=release&color=6b34db)](https://github.com/konanguyen/ARTEX/releases)
[![Downloads](https://img.shields.io/github/downloads/konanguyen/ARTEX/total?color=6b34db)](https://github.com/konanguyen/ARTEX/releases)
[![License](https://img.shields.io/github/license/konanguyen/ARTEX?color=6b34db)](../../LICENSE)
[![CI](https://github.com/konanguyen/ARTEX/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/konanguyen/ARTEX/actions/workflows/ci.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/konanguyen/ARTEX?color=6b34db)](../../go.mod)

[Bắt đầu nhanh](#bắt-đầu-nhanh) · [Khả năng](#artex-làm-được-gì) · [Ảnh chụp màn hình](#ảnh-chụp-màn-hình) · [Cơ chế hoạt động](#cơ-chế-hoạt-động) · [Tài liệu](#tài-liệu) · [Bảo mật](SECURITY.vi.md)

</div>

---

> **Được duy trì bởi [konanguyen](https://github.com/konanguyen) trên nền tảng [BaaRai/ARTEX](https://github.com/BaaRai/ARTEX)**
> (do [BaaRai](https://github.com/BaaRai) và hơn 275 cộng tác viên dẫn dắt và phát triển với hơn
> 3.400 commit kể từ `v0.3.15`; trân trọng cảm ơn [Autumn-27](https://github.com/Autumn-27) cho
> nền tảng `v0.3.15` ban đầu). Bản phát hành này giữ nguyên lõi ARTEX hiện đại — Docker/Kubernetes
> sandbox cô lập, Linux Landlock, các bộ xác minh Go tất định, proof bundle có thể replay, phiên
> trình duyệt trực tiếp, Stateful Twin, cùng phân tích offline AD, cloud, mã nguồn, binary và Android
> — đồng thời mở rộng thêm các tính năng recon, xác thực, chẩn đoán và tăng cường bảo mật riêng.

## Điểm khác biệt của `konanguyen/ARTEX`

- **Tích hợp sẵn `subdive` subdomain recon**: đóng gói sẵn binary `konanguyen/subdive`, wordlist
  SecLists đã xác minh SHA256 và skill `subdive-recon` ngay trong worker image.
- **Provider sidecar `claude-oauth`**: hỗ trợ xác thực thuê bao Claude qua `sidecar/claude-bridge`
  (Claude Agent SDK), kèm cơ chế chờ quota theo token, bảng theo dõi usage trên dashboard và cấu
  hình trên giao diện LLM profile (từ `cos7/ARTEX-claude-bughunter`).
- **Opt-in raw egress & an toàn workdir**: hỗ trợ opt-in raw egress cho worker quét UDP/raw và
  tạo workdir thực thi trước khi `chdir` (từ `extimsu/ARTEX`).
- **Xem trước archive, xuất dữ liệu riêng tư & chẩn đoán LLM**: bổ sung xem trước khôi phục
  archive ở chế độ chỉ đọc (`GET /api/task-archives/{id}/preview`), xuất approval CSV/JSON dạng
  tóm tắt bảo vệ quyền riêng tư hoặc đầy đủ (`GET /api/intercept/export`), snapshot JSON trạng
  thái task và bảng chẩn đoán timeout/gián đoạn request LLM trong bộ nhớ tại `PoolSheet` (từ
  `cskwork/scopeweaver`).
- **Tăng cường bảo mật & vận hành**: bật xác thực chứng chỉ TLS mặc định trong `api-recon`, bảo vệ
  MCP package-runner và giới hạn env map, ẩn nút **Allow** trên ChatBridge khi input chứa ký tự
  bidi/điều khiển ẩn, kèm `scripts/restore.sh` và `scripts/task-containers.sh` (từ
  `mkilijanek/ARTEX`).
- **Độ ổn định, bản địa hóa & phân phối**: tăng số lần retry kết nối LLM mặc định từ `3` lên `10`,
  bổ sung đầy đủ giao diện tiếng Việt (`web/src/i18n/locales/vi.json`) + tài liệu
  `docs/i18n/*.vi.md`, và publish image dựng sẵn tại `ghcr.io/konanguyen/artex-*`.

## ARTEX làm được gì

ARTEX không phải là một lớp bọc chat quanh scanner. Hệ thống vận hành vòng lặp khám phá khép kín
trên hai đồ thị liên kết (asset và suy luận), được hậu thuẫn bởi các bộ xác minh giao thức thực
tế và ranh giới thực thi nghiêm ngặt.

- **Proof bundle có thể replay & xác minh bản vá**: Các finding gắn với HTTP traffic đã ghi nhận,
  xuất thành gói PoC JSON/ZIP đã làm sạch (`repro.py` và `repro.sh`), và có thể replay lại trên
  mục tiêu đã vá với kết luận tất định (`reproduced`, `not_reproduced`, `inconclusive`) mà không
  cần LLM.
- **Bộ xác minh Go tất định**: Engine native cho SQL injection, chênh lệch thời gian (timing
  differentials), race condition (`RaceHTTP`), HTTP desync, né WAF/403 vi phân, dò tham số
  (`param_mine`), GraphQL, JWT/OIDC và callback out-of-band HTTP + DNS tích hợp sẵn.
- **Kiểm soát truy cập đa tài khoản & Stateful Twin**: Đồng bộ phiên trình duyệt đã xác thực vào
  vault trong bộ nhớ (`extension/`), replay request giữa các danh tính (`AuthMatrix`) kèm hoán đổi
  CSRF, và dựng mô hình trạng thái ứng dụng trực tiếp từ traffic đã ghi.
- **Vượt ra ngoài ứng dụng web**: Đồ thị đường tấn công offline cho Active Directory, AWS,
  Azure/Entra ID, GCP và Kubernetes; đồ thị bề mặt mã nguồn (Go, JS/TS, Python, Java, PHP, Ruby,
  C/C++); phân tích binary ELF, PE và Mach-O (kèm Ghidra tùy chọn); cùng phân tích tĩnh + ADB cho
  Android APK.
- **Thực thi cô lập có phanh an toàn**: Worker Docker hoặc Kubernetes tạm thời theo từng task với
  Linux Landlock, danh sách cho phép egress theo cổng, chặn phê duyệt có con người tham gia
  (`argv`/regex/string), chế độ Turbo tùy chọn, giới hạn token/lượt, bộ điều tiết nhiễu mục tiêu
  (noise governor) và đóng khung dữ liệu đầu ra không tin cậy.
- **Self-hosted & không phụ thuộc model**: Một binary Go duy nhất tích hợp giao diện Next.js và
  PostgreSQL. Hoạt động với Anthropic, `claude-oauth` (sidecar thuê bao Claude), OpenAI, relay
  tương thích OpenAI hoặc Ollama nội bộ, hỗ trợ failover và xoay vòng worker đa provider.

---

## Bắt đầu nhanh

> Lần đầu cài đặt ARTEX? Xem [INSTALL.vi.md](INSTALL.vi.md) để biết yêu cầu hệ thống, hướng dẫn
> Docker Desktop và cách xử lý sự cố.

### Lựa chọn 1: Script cài đặt một chạm (khuyến nghị)

```bash
git clone https://github.com/konanguyen/ARTEX.git
cd ARTEX
./install.sh
```

Chọn **1) all-Docker**. Script sẽ cấu hình `.env`, khởi chạy PostgreSQL, panel và runner, rồi in
ra URL đăng nhập.

### Lựa chọn 2: Image GHCR dựng sẵn (không cần build tại chỗ)

```bash
git clone https://github.com/konanguyen/ARTEX.git
cd ARTEX
cp .env.example .env            # thiết lập POSTGRES_PASSWORD và ARTEX_RUNNER_TOKEN (openssl rand -hex 32)
docker compose -f docker-compose.ghcr.yml --profile build-only pull
docker compose -f docker-compose.ghcr.yml up -d
```

Mở **http://localhost:8787** và dán setup token dùng một lần được in khi khởi động:

```bash
docker compose logs artex | grep "Setup token"
```

### Lựa chọn 3: Gói binary dựng sẵn (Linux, GitHub Releases)

Tải file ZIP cho Linux từ [GitHub Releases](https://github.com/konanguyen/ARTEX/releases). Mỗi gói
giải nén vào thư mục `artex-<version>-linux-<arch>/`; di chuyển thư mục này tới đường dẫn thuộc
quyền sở hữu của root mà UID `10001` có thể đi qua các thư mục cha (ví dụ `/opt/artex` mode
`0755`, không đặt trong `/root` hay thư mục home `0750`).

Triển khai native binary yêu cầu **Linux chạy dưới quyền `root`**, một **PostgreSQL 16+** có
sẵn và **`artex-runner`** truy cập được qua loopback (build từ `./cmd/artex-runner`, vì gói release
chỉ chứa panel) dùng chung `/opt/artex/data` và `/opt/artex/keys`:

```bash
# 1. Đặt thư mục đã giải nén trực tiếp tại /opt/artex:
unzip artex-<version>-linux-amd64.zip -d /tmp
sudo mv /tmp/artex-<version>-linux-amd64 /opt/artex
sudo chown -R root:root /opt/artex && sudo chmod 0755 /opt/artex

# 2. Pull các image sandbox tương ứng và khởi chạy artex-runner trên host:
docker pull ghcr.io/konanguyen/artex-worker:<version>
docker pull ghcr.io/konanguyen/artex-egress-proxy:<version>
export ARTEX_RUNNER_TOKEN="<your-runner-token>"
export ARTEX_RUNNER_ADDR="127.0.0.1:8789"
export ARTEX_WORKER_IMAGE="ghcr.io/konanguyen/artex-worker:<version>"
export ARTEX_EGRESS_PROXY_IMAGE="ghcr.io/konanguyen/artex-egress-proxy:<version>"
export ARTEX_WORKSPACE_ROOT="/opt/artex/data/tasks"
export ARTEX_AUDIT_ROOT="/opt/artex/data/egress-audit"
export ARTEX_KEYS_ROOT="/opt/artex/keys"
./artex-runner

# 3. Cấu hình và khởi động panel từ /opt/artex (ở một terminal khác):
cd /opt/artex
cp config.example.json config.json   # điền PostgreSQL DSN của bạn (skill_dir khớp /opt/artex/skills; xóa nếu đổi chỗ)
export ARTEX_RUNNER_URL="http://127.0.0.1:8789"
export ARTEX_RUNNER_TOKEN="<your-runner-token>"
sudo -E ./start.sh                   # khởi động ARTEX tại http://localhost:8787
```

- **Windows (Docker Desktop):** dùng Lựa chọn 1 (`./install.sh` trên Git Bash tự động nạp thêm
  `docker-compose.desktop.yml`) hoặc Lựa chọn 2 kèm `-f docker-compose.desktop.yml`.
- **macOS (Docker Desktop):** dùng Lựa chọn 2 kèm `-f docker-compose.desktop.yml` (hoặc các lệnh
  Compose thủ công trong [INSTALL.vi.md](INSTALL.vi.md#docker-desktop-trên-windows-và-macos);
  `./install.sh` chỉ tự áp dụng overlay Desktop trên Windows). Cơ chế hạ quyền cho bare-binary không
  được hỗ trợ trên Windows và macOS.
- Để build từ mã nguồn, xác minh chữ ký bản phát hành, cấu hình reverse proxy và Helm chart cho
  Kubernetes, xem [INSTALL.vi.md](INSTALL.vi.md) và tài liệu đầy đủ
  [Deployment, Config & Ops Reference](../DEPLOYMENT.md).

---

## Ảnh chụp màn hình

| Tasks | Findings |
| :---: | :---: |
| ![Tasks](../../screenshots/tasks.png) | ![Findings](../../screenshots/findings.png) |

| Execution | Exploration graph |
| :---: | :---: |
| ![Execution](../../screenshots/sessions.png) | ![Exploration graph](../../screenshots/graph.png) |

| Asset coverage graph | Traffic recording |
| :---: | :---: |
| ![Asset coverage graph](../../screenshots/assets_test.png) | ![Traffic](../../screenshots/traffic.png) |

<details>
<summary>Thêm ảnh chụp màn hình (chat, phê duyệt chặn, assets, agents, LLM, logs)</summary>

| Chat có con người tham gia | Phê duyệt chặn (Interception) |
| :---: | :---: |
| ![Chat](../../screenshots/chat.png) | ![Interception](../../screenshots/intercept.png) |

| Assets | Quản lý Agent |
| :---: | :---: |
| ![Assets](../../screenshots/assets.png) | ![Agent](../../screenshots/agents.png) |

| Cấu hình LLM | Backend logs |
| :---: | :---: |
| ![LLM](../../screenshots/llm.png) | ![Logs](../../screenshots/logs.png) |

</details>

---

## Cơ chế hoạt động

ARTEX tách biệt **những gì đang tồn tại trên mục tiêu** với **những gì đã được kiểm thử** bằng hai
đồ thị PostgreSQL liên kết với nhau:

- **Asset graph (dùng chung theo company):** Cây chuẩn hóa gồm domain, subdomain, IP, service, app
  và endpoint với cơ chế tự động khử trùng lặp và theo dõi độ phủ.
- **Exploration graph (theo từng task):** Chuỗi phả hệ có hướng gồm các node `goal`, `intent`,
  `fact`, `finding` và `hint` nối với nhau qua các cạnh `spawns`, `derived_from`, `yields` và
  `proves`.
- **Neo & vòng lặp khép kín:** `exploration_anchors` gắn mọi intent, fact và finding vào các asset
  cụ thể. Bất kỳ thay đổi nào trên đồ thị đều đánh thức planner để điều phối intent tập trung tới
  các worker chạy song song. Worker thực thi công cụ qua MITM proxy ghi nhận traffic (`:8788`),
  chia sẻ bộ nhớ tìm kiếm trace giữa các intent và ghi ngược bằng chứng cho tới khi các goal được
  chứng minh.

```mermaid
flowchart LR
  subgraph EG["Exploration graph (per task)"]
    direction TB
    G["goal"]
    I1["intent A"]
    F1["fact"]
    I2["intent B"]
    FD["finding"]
    G -->|spawns| I1
    I1 -->|yields| F1
    F1 -->|derived_from| I2
    I2 -->|proves| FD
  end
  subgraph AG["Asset graph (shared per company)"]
    direction TB
    RD["root_domain"]
    SD["subdomain"]
    SV["service"]
    EP["endpoint"]
    RD --> SD --> SV --> EP
  end
  I1 -. anchor .-> SD
  F1 -. anchor .-> SV
  I2 -. anchor .-> EP
  FD -. anchor .-> EP
```

Xem [docs/ARCHITECTURE.md](../ARCHITECTURE.md) để biết bản đồ package ở mức mã nguồn, ranh giới
tin cậy và chi tiết schema cơ sở dữ liệu.

---

## Tài liệu

| Lĩnh vực | Hướng dẫn |
| :--- | :--- |
| **Cài đặt & triển khai** | [INSTALL.vi.md](INSTALL.vi.md) · [Deployment, Config & Ops Reference](../DEPLOYMENT.md) · [Operations & Key Rotation](../OPS.md) · [Local systemd](../local-systemd-deployment.md) |
| **Cô lập & bảo mật** | [SECURITY.vi.md](SECURITY.vi.md) · [Container Sandbox & Egress](../SANDBOX.md) · [Linux Landlock](../LANDLOCK.md) · [LLM Data Retention](../llm-data-retention.md) |
| **Bằng chứng & traffic** | [Proof Bundles & Verify-Fix](../proof-bundles.md) · [Browser Sessions & AuthMatrix](../browser-sessions.md) · [Traffic Evidence](../vulnerability-traffic-evidence.md) · [Rewrite Rules](../traffic-rewrite-rules.md) · [HAR Import/Export](../traffic-har.md) |
| **Tấn công & đồ thị** | [Active Directory Graph](../ad-graph.md) · [Cloud & Kubernetes Graph](../cloud-graph.md) · [Code Graph](../code-graph.md) · [Binary Surface](../binary-surface.md) · [Ghidra Sidecar](../ghidra.md) · [Android APK](../android.md) · [Injection Probes](../injection-probes.md) |
| **Model, MCP & chế độ** | [Local Models (Ollama)](../local-models.md) · [MCP Server](../MCP_SERVER.md) · [CTF Mode](../ctf-mode.md) · [Chat Bridges (Telegram)](../chat-bridge.md) · [Scanner User-Agent & SOC Correlation](../scanner-user-agent.md) |
| **Đóng góp** | [CONTRIBUTING.vi.md](CONTRIBUTING.vi.md) · [Architecture Companion](../ARCHITECTURE.md) · [CHANGELOG.md](../../CHANGELOG.md) |

---

## Phát triển

Yêu cầu **Go 1.26+**, **Node.js 22+** và **PostgreSQL 16+**.

```bash
./dev.sh                                # backend (:8787), proxy (:8788), và Next.js HMR (:3000)
go test ./...                           # Go unit tests
cd web && npm ci && node scripts/run-tests.mjs  # frontend tests
```

Xem [CONTRIBUTING.vi.md](CONTRIBUTING.vi.md) để biết hướng dẫn đóng góp và lưu ý cô lập test.

---

## Bảo mật

Vui lòng báo cáo lỗ hổng bảo mật một cách riêng tư qua
[GitHub Security Advisories](https://github.com/konanguyen/ARTEX/security/advisories/new) thay vì
mở issue công khai. Chính sách đầy đủ, mốc thời gian công bố và ghi chú tăng cường bảo mật nằm ở
[SECURITY.vi.md](SECURITY.vi.md).

---

## Ghi công và tác phẩm tiền nhiệm

Xây dựng trên nền tảng [BaaRai/ARTEX](https://github.com/BaaRai/ARTEX) và đóng góp của hơn 275
cộng tác viên ARTEX, trân trọng cảm ơn [Autumn-27](https://github.com/Autumn-27) với nguyên mẫu
`v0.3.15` ban đầu, cùng các fork cộng đồng
([extimsu/ARTEX](https://github.com/extimsu/ARTEX),
[mkilijanek/ARTEX](https://github.com/mkilijanek/ARTEX),
[cskwork/scopeweaver](https://github.com/cskwork/scopeweaver),
[cos7/ARTEX-claude-bughunter](https://github.com/cos7/ARTEX-claude-bughunter)) cho các tính năng
được port vào.

Tác phẩm tiền nhiệm: [Cairn](https://github.com/oritera/Cairn) và giao diện chi tiết phê duyệt lấy
cảm hứng từ [AegisHook](https://github.com/RuoJi6/AegisHook).

---

## Giấy phép và mục đích sử dụng hợp lệ

Phát hành theo giấy phép **GNU Affero General Public License v3.0 (AGPL-3.0)**; xem
[LICENSE](../../LICENSE).
