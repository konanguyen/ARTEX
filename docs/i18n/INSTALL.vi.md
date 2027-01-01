# Cài đặt ARTEX

[English](../../INSTALL.md) · [Bahasa Indonesia](INSTALL.id.md) · [Deutsch](INSTALL.de.md) · [日本語](INSTALL.ja.md) · [Русский](INSTALL.ru.md) · [简体中文](INSTALL.zh-CN.md) · [Tiếng Việt](INSTALL.vi.md)

ARTEX là hệ thống self-hosted. Cách cài đặt được hỗ trợ chính thức là Docker Compose, giúp khởi
chạy đồng thời ARTEX và PostgreSQL. Bạn cần một LLM API key để chạy khám phá, nhưng console vẫn
khởi động được khi chưa có key và bạn có thể thêm sau trong giao diện UI.

| Cách cài | Yêu cầu | Dùng khi |
| --- | --- | --- |
| Script một chạm | Docker kèm Compose v2, hoặc Go 1.26 và Node 22 | Muốn script tự chọn Docker hoặc build tại chỗ |
| Docker Compose | Docker Engine 28+ hoặc Docker Desktop, Compose v2, buildx | Muốn xem và kiểm soát từng bước |
| Binary dựng sẵn hoặc build từ nguồn | Go 1.26, Node 22, PostgreSQL có sẵn, Linux chạy quyền root | Không thể chạy Docker hoặc muốn dùng một binary duy nhất |

## Yêu cầu

- Docker Engine có plugin Compose v2 và plugin buildx. Docker Desktop đã bao gồm cả hai. Bản
  build từ checkout sẽ dừng ở lỗi `failed to parse platform` nếu thiếu buildx.
- Rootless Podman hoạt động được cho container engine khi API socket của nó truy cập được dưới
  dạng Unix socket. Runner luôn kết nối tới `/var/run/docker.sock` bên trong container, còn
  Compose mount phía host từ `ARTEX_DOCKER_SOCK`; `install.sh` và `update.sh` tự dò socket
  rootless Podman (`podman info`), kiểm tra hợp lệ và ghi vào `.env`. Tự đặt `ARTEX_DOCKER_SOCK`
  cho mọi đường dẫn engine khác. Mạng của task, giới hạn cgroup, publish port và quyền sở hữu
  workspace dưới rootless Podman chưa được kiểm chứng hoàn toàn (#799; tiếp nối #742), nên script
  vẫn cảnh báo thay vì khẳng định hỗ trợ đầy đủ.
- PostgreSQL 16 được khởi chạy sẵn bởi các file Compose. Binary chạy trực tiếp hoặc container
  độc lập cần một database có sẵn.
- Một API key tương thích Anthropic hoặc OpenAI để khám phá (hoặc dùng `claude-oauth` sau khi cài).
  Có thể đặt trong `.env` hoặc thiết lập sau tại **System, LLM**.
- Cổng 8787 (console) và 8788 (recording proxy) đang trống trên host.

## Lựa chọn 1: script một chạm, khuyến nghị

```bash
git clone https://github.com/konanguyen/ARTEX.git
cd ARTEX
./install.sh
```

Chọn **1) all-Docker**. Script sẽ tạo `.env`, khởi động toàn bộ stack và in ra URL. Nó cũng có
thể tự cài đặt Docker trên các bản phân phối Linux được hỗ trợ.

Mở <http://localhost:8787>. Ở lần truy cập đầu tiên, `/setup` sẽ hỏi setup token dùng một lần
được in ra lúc khởi động:

```bash
docker compose logs artex | grep "Setup token"
```

## Lựa chọn 2: Docker Compose thủ công

```bash
git clone https://github.com/konanguyen/ARTEX.git
cd ARTEX
[ -f .env ] || cp .env.example .env   # đặt POSTGRES_PASSWORD, tùy chọn thêm LLM key
# đặt cả ARTEX_RUNNER_TOKEN: Compose từ chối khởi động nếu biến này rỗng
# (openssl rand -hex 32)
docker compose build artex artex-runner
docker compose --profile build-only build artex-worker artex-egress-proxy
docker compose up -d
docker compose logs artex | grep "Setup token"
```

`ARTEX_RUNNER_TOKEN` được để trống sẵn trong `.env.example` có chủ đích: đây là bí mật dùng chung
giữa panel và runner, nên mỗi bản cài đặt cần giá trị riêng. Hãy dán chuỗi do `openssl rand -hex 32`
in ra vào sau `ARTEX_RUNNER_TOKEN=` trước khi chạy lệnh `docker compose` đầu tiên. Trên PowerShell
nơi có thể thiếu `cp` và `openssl`, hai bước tương đương là:

```powershell
if (-not (Test-Path .env)) { Copy-Item .env.example .env }   # giữ nguyên .env nếu đã có
$b = New-Object byte[] 32
[System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b)
-join ($b | ForEach-Object { $_.ToString('x2') })   # dán kết quả vào sau ARTEX_RUNNER_TOKEN=
```

Cả hai lệnh build đều bắt buộc: `artex-worker` và `artex-egress-proxy` là các service chỉ-build
mà runner khởi tạo cho từng task, còn một lệnh `docker compose up -d --build` thông thường sẽ bỏ
qua chúng (khiến task đầu tiên lỗi `No such image: artex-egress-proxy:local`, #900).

Mở <http://localhost:8787>, dán setup token rồi chọn mật khẩu cho console.

Kiểm tra stack:

```bash
docker compose ps
docker compose port artex 8787
curl -sS http://127.0.0.1:8787/api/health
```

`/api/health` trả về `{"ok":true}` mà không cần session. `docker compose port` phải hiển thị
`127.0.0.1:8787`.

### Docker Desktop trên Windows và macOS

Docker Desktop phục vụ host bind mount theo cách làm hỏng bài tự kiểm tra cô lập agent, nên
container `artex` có thể khởi động lại liên tục với lỗi `self-test failed`. Hãy ghép thêm file
named-volume:

```bash
# Từ bản checkout này — các sandbox image chỉ-build cần được build tường minh (#900):
docker compose build artex artex-runner
docker compose --profile build-only build artex-worker artex-egress-proxy
docker compose -f docker-compose.yml -f docker-compose.desktop.yml up -d
```

Dùng cùng cặp `-f` cho các lệnh sau đó (`logs`, `up -d artex`, `down`). Trên Windows, `./install.sh`
(Git Bash) tự động ghép overlay bằng cách đặt `COMPOSE_FILE` trong `.env` để các lệnh
`docker compose` sau và `./update.sh` tự nhận. Nếu `./keys` đã chứa khóa của bản triển khai
bind-mount, script sẽ để trống `COMPOSE_FILE`: hãy nạp dữ liệu vào volume như phần hướng dẫn bên
dưới rồi mới đặt biến này. Docker Engine bên trong WSL2 với repo nằm dưới `/mnt/c` cũng gặp vấn
đề tương tự: hãy dùng overlay hoặc chuyển checkout sang filesystem gốc của WSL2. Xem mục
[Docker Desktop on Windows and macOS](../DEPLOYMENT.md#docker-desktop-on-windows-and-macos) để biết
cách di chuyển thư mục `keys` và `data` hiện có.

### Truy cập từ máy khác

Console mặc định bind vào `127.0.0.1`. Để truy cập từ Windows khi ARTEX chạy trong WSL, từ máy
chủ từ xa hoặc từ host khác, hãy giữ bind loopback và dùng SSH tunnel:

```bash
ssh -L 8787:127.0.0.1:8787 user@server
```

sau đó mở <http://localhost:8787> trên máy bạn, hoặc mở công khai có chủ đích:

```bash
# .env
ARTEX_BIND_ADDR=0.0.0.0
```

```bash
docker compose up -d artex
```

Chỉ mở ra ngoài phía sau firewall hoặc reverse proxy. Setup token chỉ bảo vệ bước nhận quyền lần
đầu, không bảo vệ console sau đó.

## Các cách cài đặt khác

- Binary dựng sẵn và gói phát hành: xem [Installation](../DEPLOYMENT.md#installation) lựa chọn 3 và 5.
- Build binary từ mã nguồn: xem lựa chọn 4 cùng mục trên.
- Image GHCR dựng sẵn: từ `0.7.1` trở đi được publish và có thể pull ẩn danh; xem
  [Compose stack from the prebuilt image](../DEPLOYMENT.md#compose-stack-from-the-prebuilt-image).
- Kubernetes: Helm chart trong [`deploy/helm/artex`](../../deploy/helm/artex/README.md) chạy
  panel, PostgreSQL và sandbox runner với backend Kubernetes: mỗi task chạy trong các pod riêng và
  không mount socket container runtime. Yêu cầu Kubernetes 1.31 trở lên, CNI thực thi
  NetworkPolicy và các image từ 0.7.2 trở lên.

## Xử lý sự cố

### `required variable ARTEX_RUNNER_TOKEN is missing a value`

Compose dừng lại trước khi build hay khởi chạy bất cứ thứ gì vì thiếu `.env` hoặc dòng
`ARTEX_RUNNER_TOKEN=` đang rỗng. `.env.example` không kèm token sẵn, và chỉ `install.sh` cùng
`update.sh` mới tự sinh token. Chạy Compose từ thư mục checkout, tạo `.env` nếu chưa có và đặt
token như hướng dẫn ở [Lựa chọn 2](#lựa-chọn-2-docker-compose-thủ-công) (có sẵn lệnh PowerShell
cho Windows). Dán trực tiếp giá trị đã in ra: Compose không thực thi lệnh đặt trong `.env`, nên
một dòng như `ARTEX_RUNNER_TOKEN=$(openssl rand -hex 32)` sẽ bị từ chối khi khởi động.

Nếu `.env` đã có token mà thông báo vẫn còn, shell hiện tại đang có biến `ARTEX_RUNNER_TOKEN` rỗng
của riêng nó, và Compose đọc biến shell trước `.env`. Xóa nó bằng `unset ARTEX_RUNNER_TOKEN`, hoặc
`Remove-Item Env:ARTEX_RUNNER_TOKEN` trong PowerShell.

### `http://localhost:8787` không phản hồi

1. `docker compose ps` phải hiển thị `postgres` và `artex` đang running, không phải restarting.
2. `docker compose port artex 8787` phải hiển thị port mapping. Nếu không in ra gì, bạn đã chạy
   nhầm file Compose hoặc có file override đã gỡ bỏ phần ports.
3. Chạy `curl -sS http://127.0.0.1:8787/api/health` trên Docker host. Nếu trả về `{"ok":true}`,
   ARTEX đã chạy và vấn đề nằm ở mạng hoặc trình duyệt.
4. Đọc log khởi động: `docker compose logs --tail=120 artex`. Không chia sẻ setup token ra ngoài.
5. Nếu trình duyệt không nằm trên Docker host, xem [Truy cập từ máy khác](#truy-cập-từ-máy-khác).

### Container `artex` khởi động lại liên tục

Tìm `self-test failed` hoặc `crash` trong log. Trên Docker Desktop, hoặc với Docker Engine trong
WSL2 trên `/mnt/c`, hãy dùng [Desktop overlay](#docker-desktop-trên-windows-và-macos). Trên Linux
thuần, kiểm tra xem `./data`, `./keys` và `./skills` có nằm trên filesystem thực thi quyền sở
hữu POSIX hay không, chứ không phải mount Windows hay 9p.

### SELinux từ chối truy cập `./data`, `./keys` hoặc `./skills`

Trên Fedora, RHEL, Rocky hoặc Alma bật SELinux enforcing, bind mount cần có label. Ghép thêm file
overlay tùy chọn để gắn label riêng `:Z` cho `./data` và `./keys` (chỉ container ARTEX đọc được
khóa) và label dùng chung `:z` cho `./skills` (để các sandbox worker cũng đọc được):

```bash
docker compose -f docker-compose.yml -f docker-compose.selinux.yml up -d
```

Không gắn `:z` cho `./data` hay `./keys`: label dùng chung cho phép container khác trên host đọc
khóa mã hóa. Vì cùng lý do, không đặt bí mật trong `./skills`. Label dùng chung cũng cho phép tiến
trình ở container khác ghi vào `./skills` nếu quyền file cho phép.

Một file trong `./skills` vẫn có thể bị gắn label mà sandbox worker không đọc được. Một skill tạo
trong panel (skill mới hoặc file mới trong skill) có thể nhận label riêng của container panel, và
file di chuyển vào `./skills` trên host giữ nguyên label cũ (`mv` và `cp -a` giữ label, chép đè
file có sẵn cũng vậy; chỉ file tạo mới hoặc copy mới vào đó mới nhận label dùng chung). Khởi
động lại container không sửa triệt để lỗi này: Podman bỏ qua việc gắn lại label cho volume đã
gắn trước đó. Hãy gắn lại label trên host (`-H` đi theo `./skills` nếu là symlink), rồi kiểm tra
file có hiện `container_file_t:s0` không:

```bash
sudo chcon -R -H -t container_file_t -l s0 ./skills
ls -RZ ./skills/
```

### `docker buildx version` bị lỗi

Cài đặt plugin buildx:

- Debian/Ubuntu: `sudo apt-get install docker-buildx-plugin`
- Fedora: `sudo dnf install docker-buildx-plugin`
- macOS với Colima: `brew install docker-buildx`

### Bản build nội bộ dừng với lỗi `agent isolation self-test failed`

Binary chạy ngoài Docker (`./install.sh` lựa chọn 2, `./start.sh`, `./artex`) chạy tiến trình
agent dưới executor không đặc quyền (uid 10001), và quá trình khởi động sẽ fail-closed nếu không
kiểm tra được cô lập đó:

- `the server is not root` hoặc `the privilege drop is off`: chạy ARTEX bằng root, ví dụ
  `sudo ./start.sh`.
- `the probe did not run through the Bash shim: exit status 126 ... Permission denied`: thư mục
  chứa khóa chính là thư mục của binary `artex`, vốn bị server đặt mode 0700 khiến executor không
  chạy được binary. Bản build từ checkout hiện tại mặc định dùng `keys/` nằm cạnh binary. Với bản
  build cũ hơn, khởi chạy với `ARTEX_JWT_KEY_DIR="$PWD/keys"` sau khi chuyển `jwt.key` và
  `secret.key` hiện có vào `keys/` (thiếu `secret.key` sẽ không giải mã được các bí mật đã lưu),
  và `chmod 755` một lần cho thư mục chứa binary.

### `fork/exec /usr/bin/bash: no such file or directory`

Công cụ Bash của agent khởi chạy `bash` trước khi chạy lệnh của bạn, nên lệnh của bạn chưa hề
chạy. Đây là lỗi của host hoặc image, không phải lỗi lệnh. Bên trong container hoặc trên host:

```bash
ls -l /usr/bin/bash /bin/bash /bin/sh
file /usr/bin/bash
ldd /usr/bin/bash
```

Cài đặt bash nếu thiếu (`apt-get install -y bash` trên Debian/Ubuntu, `apk add bash` trên Alpine).
Nếu chỉ có `/bin/bash`, tạo đường dẫn kỳ vọng bằng `ln -s /bin/bash /usr/bin/bash` dưới quyền root,
hoặc dùng Docker image chính thức vốn đã có sẵn bash. Khởi động lại ARTEX sau khi sửa.

### Góc trên bên phải hiển thị `dev`

`dev` nghĩa là bản build không mang nhãn phiên bản, chứ không phải khác nhánh. Bản checkout build
qua `install.sh` hoặc `update.sh` trên `main` hiện tại sẽ gắn `ARTEX_VERSION` từ `git describe` và
`ARTEX_REVISION` từ `git rev-parse HEAD`. Để nhận diện bản build nội bộ cũ hơn, chạy `git describe
--tags --always --dirty` hoặc `git rev-parse HEAD` trong thư mục checkout đã dùng để build nó. Nếu
checkout không còn, image ID và ngày build là những thông tin nhận dạng còn lại duy nhất.

### Cổng 8787 hoặc 8788 đã bị chiếm dụng

Dừng tiến trình đang dùng cổng (`ss -ltnp | grep 8787`) hoặc đổi cổng phía host trong
`docker-compose.yml`. Cổng phía container vẫn giữ là 8787.

### Tôi làm mất setup token

Token được in ra lúc khởi động. Đọc lại từ log container hiện tại:

```bash
docker compose logs artex | grep -i "setup token"
```

Nếu quá trình thiết lập lần đầu đã hoàn tất, hãy dùng mật khẩu console. Khởi động lại stack không
đặt lại mật khẩu đã có.

### Không pull được image GHCR

`ghcr.io/konanguyen/artex:<tag>` có thể pull không cần thông tin xác thực GHCR nếu package để
public. Lỗi `denied` nghĩa là tag bị sai chính tả, package chưa mở public hoặc chưa publish tag đó:
hãy đặt `ARTEX_IMAGE_TAG` thành tag đã publish, hoặc dùng cách build từ checkout ở
[Lựa chọn 2](#lựa-chọn-2-docker-compose-thủ-công).

## Cập nhật và sao lưu

Cập nhật bản build từ checkout bằng `./update.sh`, hoặc sau khi `git pull` hãy build lại các image
bằng hai lệnh `docker compose … build` ở [Lựa chọn 2](#lựa-chọn-2-docker-compose-thủ-công) (lệnh
kèm `--profile build-only` sẽ build lại cả các sandbox image theo task) rồi chạy
`docker compose up -d`. Sao lưu PostgreSQL, `./data` và `./keys`: xem
[Backups](../DEPLOYMENT.md#backups). Một bản dump database thiếu `keys/secret.key` sẽ không thể
khôi phục các bí mật đã mã hóa.

## Cần trợ giúp

Mở issue cài đặt kèm theo hệ điều hành, cấu hình Docker, phương thức cài đặt, kết quả
`docker compose ps`, thông báo lỗi chính xác và 120 dòng log cuối. Nhớ xóa setup token, mật khẩu,
API key và dữ liệu mục tiêu trước khi đăng.
