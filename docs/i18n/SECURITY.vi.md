# Chính sách Bảo mật

[English](../../SECURITY.md) · [Deutsch](SECURITY.de.md) · [日本語](SECURITY.ja.md) · [Русский](SECURITY.ru.md) · [简体中文](SECURITY.zh-CN.md) · [Tiếng Việt](SECURITY.vi.md)

## Các phiên bản được hỗ trợ

ARTEX là công cụ kiểm thử xâm nhập tự hành. Các bản vá bảo mật chỉ được cung cấp cho nhánh phát hành chính thức mới nhất. Nhánh `main` không được coi là bản phát hành ổn định và có thể thay đổi bất cứ lúc nào.

Chỉ nhánh phát hành mới nhất nhận được bản vá bảo mật. Các bản cũ hơn không còn được vá; vui lòng nâng cấp lên bản phát hành mới nhất.

Lưu ý:
- Vui lòng nâng cấp lên bản phát hành mới nhất trước khi báo cáo lỗ hổng.
- Các fork, bản build tùy biến từ commit bất kỳ và phiên bản đã chỉnh sửa không nằm trong phạm vi hỗ trợ chính thức.

## Báo cáo Lỗ hổng

**Không mở issue công khai cho lỗ hổng bảo mật.**

Đăng nhập GitHub và sử dụng [biểu mẫu báo cáo lỗ hổng riêng tư](https://github.com/konanguyen/ARTEX/security/advisories/new). Bạn cũng có thể truy cập từ tab **Security and quality** của repo tại mục **Advisories** → **Report a vulnerability**. Đây là kênh tiếp nhận báo cáo duy nhất.

Vui lòng cung cấp:
- Mô tả lỗ hổng và tác động dự kiến.
- Phiên bản ARTEX và/hoặc mã hash commit.
- Môi trường chạy (OS, Docker/local, PostgreSQL, LLM provider, v.v.).
- Các bước tái hiện tối thiểu (PoC).
- Log, ảnh chụp màn hình hoặc traffic mẫu đã **xóa bỏ dữ liệu nhạy cảm**.
- Hướng khắc phục đề xuất, nếu có.

**Không gửi** dữ liệu thật của bên thứ ba, thông tin xác thực, token, dữ liệu khách hàng hoặc nội dung nhạy cảm chưa che chắn.

## Phạm vi và Kiểm thử Được ủy quyền

ARTEX là công cụ bảo mật tấn công. Chỉ kiểm thử trên:
- Triển khai ARTEX của chính bạn trong môi trường lab hoặc nội bộ;
- Hệ thống do bạn sở hữu;
- Mục tiêu được ủy quyền rõ ràng bằng văn bản (bug bounty, hợp đồng pentest, v.v.).

Nghiêm cấm kiểm thử, quét hoặc khai thác hệ thống của bên thứ ba khi chưa có sự cho phép rõ ràng. Các báo cáo vi phạm nguyên tắc này có thể bị đóng mà không xử lý.

## Đầu vào Tin cậy và Thực thi Phạm vi (Scope)

ARTEX tin tưởng file đầu ra của scanner (`output.json`) mà `ingest_bbot` đọc vào. Trường `scope_distance` gắn trên các sự kiện liên quan đến scope là kết luận của chính scanner và được nạp nguyên trạng: sự kiện được scanner đánh dấu trong scope (theo cấu hình `-s`/`--no-scope` của nó) được coi là hợp lệ trong scope mà không kiểm tra lại với bộ rule của ARTEX.

Ranh giới tin cậy được thực thi khi chèn asset là `insert_assets`, vốn cho mọi ứng viên chạy qua `EvaluateAssetGate`: rule chặn luôn được áp dụng, và allow-list của task được thực thi nếu có cấu hình. Ứng viên bị từ chối sẽ trả về lỗi `insertion forbidden` cho asset đó và không bao giờ được chèn vào, do đó không thể đi tới bước thực thi task. `in_scope_not_asset` trong kết quả `ingest_bbot` là một bộ đếm khác: các sự kiện trong scope nhưng không thuộc loại asset (finding và tương tự).

Khoảng hở được chấp nhận: khi task không có allow-list, không có allow rule nào để áp dụng (block rule vẫn chạy), và bất kỳ host nào trên sự kiện trong scope mà không bị chặn đều đi vào đồ thị dưới dạng asset. Người vận hành chỉ dựa vào rule scope của scanner nên cấu hình allow-list cho từng task, hoặc rà soát `output.json` trước khi đưa vào ARTEX. Việc kiểm tra chéo các sự kiện đã nạp với bộ rule riêng của ARTEX sẽ làm thay đổi ý nghĩa cấu hình scanner hiện có của người vận hành, nên được xem là một câu hỏi thiết kế có chủ đích (xem #317), không phải lỗ hổng được chấp nhận.

## Liệt kê Model Outbound (`POST /api/llm/models`)

`POST /api/llm/models` tải danh sách model từ endpoint provider và HTTP proxy tùy chọn được gửi trong request. Mặc định, ARTEX chỉ cho phép URL `http` và `https` có host phân giải hoàn toàn ra địa chỉ IP công cộng (chặn loopback, mạng nội bộ RFC1918, IPv6 unique-local `fc00::/7`, link-local/cloud metadata như `169.254.169.254`, địa chỉ không xác định và multicast, CGNAT `100.64.0.0/10`, dải benchmark `198.18.0.0/15`, `192.0.0.0/24` và khối dự phòng `240.0.0.0/4`; địa chỉ NAT64 `64:ff9b::/96` hoặc 6to4 `2002::/16` được đánh giá theo IPv4 nhúng bên trong), đồng thời thực thi các kiểm tra tương tự khi redirect và lúc quay số kết nối. Phản hồi khác 200 từ endpoint chỉ báo mã trạng thái; không trả về phần body. Giá trị mặc định Ollama nội bộ (`http://127.0.0.1:11434/v1`) chỉ được phép khi request để trống `base_url` cho provider `ollama`.

Người vận hành chạy gateway LLM self-hosted hoặc Ollama trên mạng LAN hay Docker bridge có thể cho phép các endpoint cụ thể bằng `ARTEX_LLM_PRIVATE_ENDPOINTS`, một danh sách phân tách bởi dấu phẩy gồm các mục `host:port` chính xác (ví dụ `127.0.0.1:11434,host.docker.internal:11434,192.168.1.10:11434`). Một URL có `host:port` khớp mục trong danh sách có thể phân giải ra loopback hoặc địa chỉ nội bộ, hoặc địa chỉ trong `100.64.0.0/10` hay `198.18.0.0/15` (mạng overlay, bộ phân giải fake-IP), trong khi hạn chế scheme, chặn link-local/cloud-metadata, các dải dự phòng khác ở trên và xác thực redirect vẫn áp dụng; mọi thứ khác vẫn bị từ chối. Để trống hoặc không đặt `ARTEX_LLM_PRIVATE_ENDPOINTS` sẽ giữ chính sách chỉ-public nghiêm ngặt. `0.0.0.0/8` nhìn chung cũng bị từ chối, nhưng endpoint nằm trong danh sách có thể phân giải ra duy nhất địa chỉ `0.250.250.254` mà OrbStack cấp cho `host.docker.internal`.

## Cô lập Tiến trình Agent

### Đích mạng quản trị (Management-network)

Egress của task khi `ARTEX_SANDBOX=required` từ chối `100.64.0.0/10` và
`fd7a:115c:a1e0::/48`, bao gồm cả dạng IPv4-mapped và NAT64/6to4 chuẩn.
Ngay cả một CIDR chính xác của task hay `0.0.0.0/0` / `::/0` cũng không thể mở các dải này.
Quy tắc áp dụng cho worker proxy và các công cụ của panel dùng `sandbox.EgressPolicy`;
nó không bổ sung cô lập mạng cho chế độ tắt sandbox hoặc dịch vụ browser/MCP bên ngoài. Hãy đặt các dịch vụ đó sau chính sách mạng riêng của chúng.

Notification HTTP/SMTP và Telegram chat bridge từ chối các dải tương tự tại thời điểm kết nối. Với tích hợp self-hosted, đặt
`ARTEX_NOTIFY_PRIVATE_ENDPOINTS` thành các mục `host:port` chính xác phân tách bởi dấu phẩy,
ví dụ `relay.example:443,[fd7a:115c:a1e0::42]:8443`. Khởi động lại panel với biến môi trường mới sau khi thêm hoặc xóa mục. Với Compose, hãy tạo lại container panel: `docker compose restart` vẫn giữ nguyên biến môi trường cũ.
Hostname ngoại lệ phải là ASCII (dùng Punycode cho domain quốc tế hóa)
và không phân biệt hoa thường; dấu chấm ở cuối phải khớp chính xác vì nó thay đổi hành vi tìm kiếm DNS. Cổng là bắt buộc, kể cả cổng mặc định.
Địa chỉ IPv6 dạng literal có thể kèm interface zone, ví dụ
`[fd7a:115c:a1e0::42%eth0]:443` (dùng ký tự `%` trực tiếp, không mã hóa URL `%25`).
Zone có phân biệt hoa thường và phải khớp chính xác; một mục có zone không cấp quyền truy cập tới địa chỉ không có zone hoặc interface khác.
Mục không hợp lệ sẽ không cấp quyền nào. Thiết lập này chỉ mở các dải mạng quản trị,
không mở loopback/link-local/metadata. `ARTEX_NOTIFY_ALLOW_LOCAL` không mở các dải mạng quản trị. Phân giải DNS tới resolver đã cấu hình và các liên kết dashboard trong tin nhắn vẫn hoạt động bình thường.

Các tích hợp LLM giữ chính sách `ARTEX_LLM_PRIVATE_ENDPOINTS` riêng.
Không allow-list dịch vụ nào cấp quyền truy cập cho công cụ của task. Các mục tiêu mạng quản trị đã đưa vào scope trước đó sẽ bị từ chối sau khi áp dụng bản nâng cấp.

Khi nâng cấp, hãy dừng thực thi các task bị ảnh hưởng và kết thúc các container/Pod worker và proxy cũ, xác nhận chúng đã tắt hẳn; giữ lại các volume workspace. Nâng cấp đồng thời mọi bản sao panel, runner, proxy image và Kubernetes chart, xác nhận không còn tiến trình panel cũ nào chạy.
Chỉ khởi động lại runner là chưa đủ: Kubernetes có thể tiếp quản các proxy đang chạy kèm image và môi trường cũ, còn cơ chế dọn dẹp khôi phục của Docker có thể thất bại.
Trước khi tiếp tục các lệnh task bị ảnh hưởng, hãy tạo lại và xác minh sandbox của chúng:
proxy phải dùng image mới và `ARTEX_NEVER_CIDRS` phải chứa các dải quản trị cùng các dạng nhúng nêu trên. Trên Kubernetes, cũng cần xác minh NetworkPolicy theo từng task đã loại trừ các dải đó; Helm admission chỉ kiểm tra lúc ghi object và không cập nhật Pod đang chạy. Chỉ kiểm tra trạng thái sẵn sàng (readiness) là chưa đủ để xác minh các từ chối này: hãy kiểm thử bằng fixture kiểm soát được. Đồng thời xác minh một công cụ của panel từ chối đích mạng quản trị kể cả khi scope task có bao gồm nó, và xác minh thông báo panel bị từ chối khi không có ngoại lệ endpoint khớp.
Giữ các task ở trạng thái dừng nếu việc thay thế hoặc xác minh thất bại.

CGNAT được chia sẻ với các mạng khác; các dải này không nhận diện mọi route của tailnet. Subnet router có thể lộ ra các prefix khác. CIDR bảo vệ tùy biến và ngoại lệ theo từng task nằm ngoài chính sách ban đầu này; phạm vi RFC1918 không liên quan và hành vi thông báo vẫn giữ nguyên.

### Cô lập Executor

Server chạy với quyền root, nhưng các tiến trình mà agent khởi chạy (Bash, shell tương tác, custom tool và stdio MCP server) chạy dưới uid và gid không đặc quyền do `-exec-uid` và `-exec-gid` (mặc định 10001) thiết lập. Chúng chỉ có quyền ghi vào các thư mục chạy (run directory) và thư mục home riêng (`<data>/exec-home`). Không thư mục làm việc nào của agent là thư mục cha của thư mục khác: main agent và planner làm việc trong `tasks/<id>/main`, worker trong `tasks/<id>/i<N>`, chat trong `sessions/<id>`. Các thư mục cha (`tasks/`, `sessions/` và `tasks/<id>`) thuộc `root:root 0755`, nên executor không thể tạo, đổi tên hay xóa mục nào ở đó, và chỉ các thư mục lá được chia sẻ với nhóm executor (setgid, 0775); khi cơ chế hạ quyền hoạt động, server tạo từng cấp mà không đi theo symlink. Khi `ARTEX_SANDBOX=required`, `tasks/<id>` cũng là `/workspace` của các container thuộc task, vốn chạy dưới uid executor: khi một agent của task bắt đầu, server chuyển nó thành root với nhóm executor, 3775 (setgid và sticky), để container có thể thêm mục vào đó nhưng không thể đổi tên hay xóa run directory. `artex-runner` vẫn giao thư mục cho uid đó khi khởi động container, và cho tới khi agent tiếp theo của task bắt đầu, tiến trình của nó cũng có thể đổi tên run directory. Các mục mà task đã có sẵn trực tiếp dưới `tasks/<id>/` trước bố cục này (file upload, file main agent ghi ở đó) không bị di chuyển và được chia sẻ lại với nhóm executor lúc khởi động và khi khôi phục archive, kể cả với task đang chạy, trong khi bản thân `tasks/<id>` vẫn là `root:root 0755`: run directory mới `main/` của main agent sẽ trống ở lượt đầu tiên, còn các artifact trước đó nằm dưới `tasks/<id>/` và chỉ truy cập được qua Bash. `keys/` (`jwt.key`, `secret.key`), file cấu hình và khóa MITM CA chỉ dành cho root, và khối environment của server không còn mang `ARTEX_PG_DSN`, `ARTEX_SECRET_KEY`, LLM API key hay proxy và base URL của LLM (trên Linux). Các file tool của agent (Read, Write, Edit, MultiEdit, LS, Glob, Grep) chạy bên trong server nhưng chỉ chạm tới thư mục làm việc của lượt chạy, với worker là thêm thư mục `shared` của task đó, và riêng Read, LS, Grep được đọc thư mục spill của chính task hoặc phiên chat đó (xem bên dưới): đường dẫn được mở qua `os.Root`, nên đường dẫn tuyệt đối ra ngoài, `..` và symlink trỏ ra ngoài đều bị từ chối, và thư mục làm việc đi qua bất kỳ symlink nào cũng bị từ chối. Executor không thể thay thế run directory hay thư mục cha của nó, nên race condition còn lại chỉ là hoán đổi giữa bước kiểm tra `EvalSymlinks` và bước mở file bên trong một run directory — điều mà executor chỉ làm được bên trong thư mục lá. `ingest_bbot` đọc file qua cùng ranh giới cô lập đó. Các script của custom tool chỉ được bảo vệ khi hạ quyền executor đang bật: khi đó chúng được ghi vào `<data>/exec-scripts`, thư mục thuộc quyền root mà executor đọc được nhưng không sửa được; khi tắt hạ quyền chúng vẫn vào `.tools/` trong run directory. Phần tràn đầu ra lệnh (command-output spill — toàn bộ output vượt giới hạn kích thước của một lần gọi tool, do Norma ghi trong server) tuân theo quy tắc tương tự: khi bật hạ quyền chúng đi vào thư mục thuộc root theo từng task hoặc phiên chat bên ngoài run directory, `<data>/spill/tasks/<id>` hoặc `<data>/spill/sessions/<id>` (root kèm nhóm executor, 0750, dưới các thư mục cha `root:root 0755`), được xóa và lưu trữ cùng task hoặc xóa cùng hội thoại. Executor không thể tạo, đổi tên hay xóa mục nào ở đó. Norma ghi file spill với mode 0600 và server chuyển sang root kèm nhóm executor, 0640, khi tool call trả về: agent đọc bằng Read, LS hoặc Grep theo đường dẫn tuyệt đối, hoặc bằng Bash nếu shell thấy thư mục data. Các file tool lấy task hoặc session từ lượt chạy chứ không từ đường dẫn, nên spill của task/session khác bị từ chối, và Write, Edit, MultiEdit, Glob đều bị từ chối tại đây. Tất cả agent của một task dùng chung thư mục spill của task đó. Khi tắt hạ quyền, spill vẫn vào `cmd-output/` trong run directory. Phần tồn đọng chưa đóng ở đây: các thao tác đọc/ghi của root theo đường dẫn khác vẫn mở và symlink do executor đặt có thể chuyển hướng chúng, gồm `ingest_scan_output`, file upload chat dưới `tasks/<id>/main/uploads/` hoặc `sessions/<id>/uploads/`, đóng gói task archive (`lstat` rồi mở theo path), và output background-task mà Norma ghi dưới `os.TempDir()/norma` (`<tmp>/norma/<session>/tasks/`): khi bật hạ quyền server tạo thư mục đó `root:root 0755` lúc khởi động trước khi bất kỳ tiến trình agent nào chạy, và từ chối khởi động nếu nó là symlink, không phải thư mục, hoặc `<tmp>/norma` đã tồn tại mà executor ghi được (cách xử lý là xóa thư mục đó hoặc đặt `TMPDIR` tới thư mục executor không ghi được). `TMPDIR` phải là đường dẫn do root kiểm soát. Cơ chế stage ảnh của `ask_operator` hẹp hơn: tạo `tasks/<id>/uploads` bằng `Mkdir` và kiểm tra bằng `Lstat`, đặt tên ngẫu nhiên `ask-operator-<unixnano>-<8 hex>.<ext>` tạo với `O_EXCL` và mode `0640`, chỉ mở nguồn khi `Lstat` và `Stat` khớp (`os.SameFile`). Docker image không có chương trình setuid và `docker-compose.yml` đặt `no-new-privileges`. Đây là lớp ngăn chặn (containment), không phải sandbox hoàn toàn: executor vẫn đọc được file world-readable dưới thư mục data, chạm tới API loopback và database nếu mạng cho phép. Các công cụ lưu trữ bền vững (custom tools, MCP servers, skills) mặc định cần người vận hành phê duyệt.

### Quy tắc chặn lệnh phá hoại tích hợp sẵn

Các quy tắc chặn lệnh phá hoại `[built-in]` được nạp sẵn (bao phủ `rm -rf`, đường dẫn hệ thống trọng yếu, `find -delete`, `shutil.rmtree`, xóa sạch đĩa, lệnh drop SQL và HTTP request phá hoại) là lớp bẫy phòng thủ theo chiều sâu chống lại các lệnh phá hoại phổ biến hoặc vô tình, không phải ranh giới bảo mật ở mức syscall toàn diện. Một lệnh chạy trong trình thông dịch không giới hạn hoặc qua script tùy ý có thể thay đổi filesystem hoặc trạng thái tương đương mà không khớp mọi mẫu. Người vận hành cần cô lập chặt chẽ filesystem và tiến trình phải chạy với `ARTEX_SANDBOX=required` (container worker riêng theo từng task với root filesystem chỉ đọc và chỉ ghi được `/workspace`). Thực thi Landlock được cấu hình riêng trên `artex-runner` qua `ARTEX_LANDLOCK`: chế độ mặc định `enforce` sẽ hạ xuống chạy không giới hạn kèm cảnh báo nếu worker không thực thi được Landlock, nên người vận hành cần chế độ fail-closed phải đặt thêm `ARTEX_LANDLOCK=required` trên runner và kiểm tra hỗ trợ Landlock của kernel/runtime trên worker.

## Kỳ vọng xử lý

Đây là dự án mã nguồn mở được duy trì trên cơ sở nỗ lực tốt nhất. Chúng tôi cố gắng xác nhận đã nhận báo cáo trong khoảng một tuần và cập nhật cho bạn, nhưng không thể cam kết mốc thời gian phản hồi hay vá lỗi cố định.

## Nếu Báo cáo Được Chấp nhận

- Chúng tôi sẽ mở một **GitHub Security Advisory** riêng tư để phối hợp xử lý.
- Chúng tôi sẽ nêu rõ bản phát hành chứa bản vá khi công bố.
- Chúng tôi có thể yêu cầu cấp mã **CVE** nếu lỗ hổng đủ điều kiện.
- Chúng tôi sẽ ghi nhận tên bạn hoặc tổ chức của bạn trong advisory nếu bạn mong muốn.
- Thời hạn công bố mặc định: **90 ngày** sau khi có bản vá, hoặc sớm hơn theo thỏa thuận hai bên. Nếu lỗ hổng đang bị khai thác ngoài thực tế, chúng tôi có thể công bố sớm hơn.

## Nếu Báo cáo Bị Từ chối

Chúng tôi sẽ giải thích lý do, ví dụ:
- Đó không phải lỗ hổng bảo mật mà là hành vi được thiết kế sẵn.
- Nằm ngoài phạm vi của ARTEX (ví dụ: lỗi ở LLM provider, PostgreSQL, Docker hoặc trình duyệt).
- Thiếu thông tin để tái hiện.
- Báo cáo chỉ nêu rằng “công cụ có thể bị lạm dụng” mà không chỉ ra khiếm khuyết kỹ thuật cụ thể nào trong ARTEX.

Khi phù hợp, chúng tôi có thể chuyển báo cáo thành issue tăng cường bảo mật công khai hoặc yêu cầu tính năng.

## Ngoài Phạm vi

Những trường hợp sau nhìn chung **không** được coi là lỗ hổng bảo mật của ARTEX:
- Tấn công hoặc quét các hệ thống bạn không sở hữu hoặc không được ủy quyền kiểm thử.
- Self-XSS, spam hoặc brute-force không tạo ra tác động thực tế.
- Tấn công DoS/DDoS quy mô lớn hoặc làm cạn kiệt tài nguyên.
- Social engineering nhắm vào maintainer hoặc người dùng.
- Vấn đề chỉ tồn tại trong dependency bên thứ ba và không ảnh hưởng tới ARTEX.
- Báo cáo rằng “ARTEX có thể dùng để tấn công hệ thống” khi người dùng có ủy quyền hợp lệ — đó là bản chất của công cụ kiểm thử xâm nhập, không phải lỗ hổng.
- Thiếu header hoặc cấu hình hardening mà không kèm tác động bảo mật cụ thể.

## Vùng An toàn (Safe Harbor)

Chúng tôi hoan nghênh nghiên cứu bảo mật có đạo đức. Nếu bạn tuân thủ chính sách này và chỉ kiểm thử trong phạm vi được ủy quyền, chúng tôi sẽ không theo đuổi hành động pháp lý đối với nghiên cứu thiện chí của bạn. Điều này không miễn trừ trách nhiệm theo pháp luật hiện hành tại nơi bạn cư trú.

## Chính sách Công bố

- Không công khai chi tiết lỗ hổng trước khi có bản vá hoặc trước khi hết thời hạn công bố phối hợp.
- Không đăng PoC công khai khi chưa có sự đồng ý của maintainer.
- Nếu không nhận được phản hồi trong thời gian hợp lý, vui lòng nhắn nhắc qua kênh liên hệ ở trên trước khi công bố.

Cảm ơn bạn đã giúp ARTEX an toàn hơn.

## Xoay vòng khóa & khởi động fail-closed

- **Khởi động fail-closed**: ARTEX siết quyền thư mục khóa về `0700` khi khởi động
  (khắc phục việc host bind mount che mất quyền `0700` của image), kiểm tra trong
  `IsolationSelfTest` xem `keys/`, `jwt.key`, `secret.key` và `config.json` có không đọc được
  bởi UID của executor hay không, và từ chối khởi động nếu kiểm tra cô lập thất bại trừ khi
  `ARTEX_ALLOW_UNISOLATED=1` được bật tường minh.
- **Xoay vòng bí mật**: Dùng `scripts/rotate-secrets.sh` (xem `docs/OPS.md`) để
  xoay vòng đồng thời `jwt.key` và `secret.key`, mã hóa lại toàn bộ bí mật trong database ở trạng
  thái nghỉ trong một transaction duy nhất và vô hiệu hóa mọi phiên JWT đang hoạt động.
