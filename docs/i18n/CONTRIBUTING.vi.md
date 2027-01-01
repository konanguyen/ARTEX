# Đóng góp

[English](../../CONTRIBUTING.md) · [Deutsch](CONTRIBUTING.de.md) · [日本語](CONTRIBUTING.ja.md) · [Русский](CONTRIBUTING.ru.md) · [简体中文](CONTRIBUTING.zh-CN.md) · [Tiếng Việt](CONTRIBUTING.vi.md)

## Đóng góp đầu tiên

- **Chia sẻ phản hồi.** Kiểm tra các [issue đang mở](https://github.com/konanguyen/ARTEX/issues) xem có vấn đề hoặc đề xuất tương tự chưa và bổ sung chi tiết vào đó. Với ý tưởng mới, hãy giải thích bạn đang cố làm gì và điều gì sẽ giúp mọi thứ dễ dàng hơn.
- **Báo lỗi.** Kèm theo cách tái hiện ngắn gọn và môi trường liên quan. Với lỗi UI, một ảnh chụp màn hình đã che thông tin nhạy cảm và phiên bản trình duyệt sẽ rất hữu ích. Xóa thông tin xác thực, URL nội bộ và dữ liệu task nhạy cảm trước khi đăng.
- **Báo cáo vấn đề bảo mật.** Không mở issue công khai cho lỗ hổng bảo mật; làm theo [SECURITY.vi.md](SECURITY.vi.md) để báo cáo riêng tư.
- **Gửi một thay đổi nhỏ.** Sửa tài liệu hoặc cải thiện UI tập trung là điểm khởi đầu tốt. Kiểm tra các [pull request đang mở](https://github.com/konanguyen/ARTEX/pulls) để tránh trùng lặp và dẫn chiếu issue liên quan trong PR của bạn.

## Pull request

- **Tối đa 7 pull request đang mở cho mỗi người đóng góp.** Repo áp dụng giới hạn tạo pull request của GitHub, tính cả bản nháp (draft): khi chạm ngưỡng, hãy đóng hoặc merge bớt trước khi mở PR mới. Việc review được thực hiện thủ công, từng thay đổi một, nên hàng đợi quá lớn sẽ làm chậm tất cả mọi người, kể cả bạn. Nếu bạn có nhiều thay đổi hơn, hãy mở một issue liệt kê chúng và chờ các PR hiện tại được review.
- **Mỗi PR một thay đổi tập trung.** Nếu thay đổi có các phần độc lập, hãy tách thành một số ít PR và ghi rõ trong mô tả mỗi PR phần nào phụ thuộc vào phần nào.
- **Giữ cho mỗi PR dễ review.** Tách các phần độc lập và nêu rõ phụ thuộc trong mô tả. Hướng tới một thay đổi nhất quán cho mỗi PR, không phải một con số dòng tùy ý. Một thay đổi cơ học lớn (file localization, tài liệu, mã sinh tự động, test fixture) vẫn ổn nếu có kiểm tra khớp key, kiểm tra schema hoặc test xác minh; hãy ghi rõ cách bạn đã xác minh. Nếu một PR quá lớn để review hoặc audit đáng tin cậy, nó sẽ được gắn nhãn `feature` và yêu cầu tách theo từng hệ thống con. PR là đơn vị review, không phải đơn vị tính năng.
- **Thay đổi về bảo mật, concurrency và cơ sở dữ liệu phải giữ nhỏ.** Chúng được review từng dòng kèm bước audit tự động trước khi merge; hãy tách sớm và cô lập phần rủi ro.
- **Mọi PR đều có phản hồi đầu tiên.** PR đang tạm dừng vẫn giữ trạng thái mở; hãy xử lý yêu cầu tách PR và yêu cầu review lại. PR trùng lặp hoặc bị thay thế sẽ được đóng kèm lý do và số PR thay thế.
- **Đến trước phục vụ trước với công việc trùng lặp.** Khi hai hoặc nhiều PR giải quyết cùng một issue hoặc cùng một lỗi, PR sớm nhất được ưu tiên trước. Phản hồi review được đăng trên PR đó để tác giả có thời gian chỉnh sửa. PR trùng lặp đến sau chỉ được merge, hoặc maintainer tự mở PR thay thế, khi PR trước bị bỏ dở hoặc không thể sửa được. Khi thay thế, cần ghi rõ trong bình luận đóng PR và ghi nhận tác giả ban đầu.
- **Mô tả rõ thay đổi.** Nêu vấn đề, thay đổi hành vi và những gì bạn đã kiểm thử. Pull request không có mô tả sẽ bị yêu cầu bổ sung.
- **Giữ bật "Allow edits by maintainers".** Giữ dấu chọn cho phép maintainer chỉnh sửa trên các pull request từ fork cá nhân để maintainer có thể xử lý xung đột nhỏ hoặc hoàn thiện chi tiết trực tiếp trên nhánh của bạn mà không mất thêm vòng trao đổi.
- **Không chỉnh sửa `CHANGELOG.md`.** Maintainer sẽ cập nhật changelog vào thời điểm phát hành; giữ nguyên `CHANGELOG.md` giúp tránh xung đột merge không cần thiết khi `main` di chuyển nhanh.
- **Hỗ trợ provider giữ ở mức tổng quát.** Mọi endpoint tương thích OpenAI hoặc Anthropic đều hoạt động qua model profile; phần tiện ích cho provider chỉ thêm dưới dạng preset trung lập (tên và base URL) hoặc hướng dẫn trong docs, không đưa logo nhà cung cấp, mã khuyến mãi, endpoint gắn cứng hay biến môi trường đặc thù theo hãng. Một wire format mới cần có schema migration, test lưu/nạp profile và test kết nối thực tế.

## Kiểm tra ứng dụng web

Sử dụng Node 22 và chạy `bash scripts/verify.sh --web-only --keep-going` từ thư mục gốc của
repo. Lệnh này kiểm tra TypeScript và chạy các bài test web. Phần tóm tắt sẽ chỉ ra cách chạy
lại từng bước lỗi. Bỏ `--keep-going` để dừng ngay ở bước hoặc trình kiểm tra tiền-test lỗi đầu
tiên.

Cả CI và `scripts/verify.sh` đều dùng `web/scripts/run-tests.mjs`, vốn tự động phát hiện mọi
script `test:*` trong `web/package.json`. Từ `web/`, chạy `node scripts/run-tests.mjs` để chỉ
chạy song song các bài test web, hoặc `npm run test:i18n` để chạy lại riêng một bộ test.

Thêm `--full` cho Biome và static build. Sử dụng bản checkout có kết thúc dòng LF cho Biome và
POSIX shell cho static build. Để tái hiện quá trình cài đặt CI sạch, chạy `(cd web && npm ci)`
trước. Trình xác minh sẽ dùng lại `web/node_modules` hiện có trừ khi lockfile mới hơn.

Trên máy có bộ nhớ hạn chế (< 4 GiB RAM), giới hạn worker build bằng
`NEXT_BUILD_CPUS=1 npm run build:static` trong `web/`.

Từ thư mục gốc của repo, chạy `bash scripts/test-verify.sh` để kiểm tra trình xác minh và CI có
dùng cùng lệnh hay không. Lệnh này không cài dependency cũng không chạy test web.

## Kiểm tra dependency Go

Job CI chính và bản build phát hành dùng phiên bản Go trong `go.mod`. Trước khi build, CI và
`scripts/verify.sh --go-only` chạy `go mod tidy -diff` để báo cáo các file module cũ và
`go mod verify` để kiểm tra thay đổi trong cache module đã tải. Nếu kiểm tra đầu tiên báo có diff,
chạy `go mod tidy` với phiên bản Go của dự án và xem lại cả `go.mod` lẫn `go.sum`. Nếu mọi dòng
trong `go.sum` bị báo thay đổi trên bản checkout Windows, hãy lưu file với kết thúc dòng LF và chạy
lại kiểm tra.

Trong Git Bash hoặc WSL, `scripts/verify.sh` sẽ thử `go.exe` nếu thiếu `go` trong `PATH` và
`gofmt.exe` nếu thiếu `gofmt`. Để ghi đè lựa chọn này, đặt `GO_CMD` hoặc `GOFMT_CMD` thành tên
file thực thi hoặc đường dẫn không kèm tham số. Ví dụ, chọn công cụ Windows một cách tường minh:

```bash
GO_CMD=go.exe GOFMT_CMD=gofmt.exe bash scripts/verify.sh --go-only
```

## Cập nhật pin Docker image

Dockerfile và service PostgreSQL trong `docker-compose.yml` dùng tag dễ đọc đi kèm digest. Hãy
rà soát các pin này định kỳ để cập nhật bản vá bảo mật upstream. Khi làm mới một pin, chạy
`docker buildx imagetools inspect <image>:<tag>` và dùng index digest cấp cao nhất. Kiểm tra xem
index có bao gồm `linux/amd64` và `linux/arm64` trước khi đề xuất cập nhật. Ghi lại digest cũ và
mới trong PR để người review có thể xác minh thay đổi.

## Issues

- Mỗi issue chỉ nêu một vấn đề. Kèm theo phiên bản hoặc commit, lệnh bạn đã chạy và kết quả kỳ vọng.

## Bảo mật

- Không mở issue công khai cho lỗ hổng trong chính ARTEX. Làm theo [hướng dẫn báo cáo riêng tư](SECURITY.vi.md#báo-cáo-lỗ-hổng).
