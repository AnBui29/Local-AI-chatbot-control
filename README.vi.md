# Bot Control Plane

Hệ thống quản lý chatbot AI chạy local cho **Zalo**, **WhatsApp** và **Facebook Messenger**.

Mặc định, ứng dụng chạy trên máy của bạn tại:

```text
http://127.0.0.1:3000
```

Dashboard dùng để quản lý bot, hội thoại, AI provider, dữ liệu huấn luyện/knowledge, chống spam, quota, token, thanh toán và kết nối nền tảng.

Được tạo bởi **AnBQ**.

---

## Tài khoản mặc định

Nếu không đăng nhập được, dùng tài khoản quản trị dự phòng:

```text
Tên đăng nhập: admin
Mật khẩu: imissher
```

Hãy đổi mật khẩu này ngay sau lần đăng nhập đầu tiên.

Nếu database được xóa và chưa có tài khoản quản trị, ứng dụng sẽ hiện màn hình thiết lập lần đầu. Khi đó, hãy tạo tài khoản admin và đặt mật khẩu mới. Có thể cấu hình tài khoản admin đầu tiên trong `.env`:

```env
CONTROL_PLANE_ADMIN_USERNAME=admin
CONTROL_PLANE_ADMIN_PASSWORD=mat-khau-manh-cua-ban
```

Các biến bootstrap chỉ được dùng khi database chưa có người dùng.

---

## Hệ thống được xây dựng bằng gì?

| Thành phần | Công nghệ |
| --- | --- |
| Backend API | Go 1.27 (`net/http`) |
| Database | SQLite (`modernc.org/sqlite`, driver Go thuần) |
| Realtime | Server-Sent Events (SSE) |
| Queue | Queue chạy trong tiến trình theo mặc định |
| Frontend | HTML, CSS và JavaScript thuần |
| Launcher desktop | Python 3.12 + Tkinter (`web_ui.py`) |
| Kết nối Zalo | Node.js + `zca-js` (`workers/zalo/zalo-js`) |
| Gateway WhatsApp | Binary GOWA (`tools/gowa/gowa.exe`) |
| Messenger | Facebook Graph API / Messenger Platform |
| AI provider | API HTTP tương thích OpenAI |
| Tùy chọn tunnel/bảo vệ biên | Cloudflare Tunnel và/hoặc Cloudflare Turnstile |

Frontend được Go control plane phục vụ trực tiếp; không cần bước build frontend riêng.

---

## Yêu cầu

Môi trường khuyến nghị:

- Windows 10/11 x64
- Python 3.12 trở lên, có Tkinter
- Node.js 20 trở lên cho connector Zalo (đã kiểm tra với Node 24)
- GOWA tại `tools/gowa/gowa.exe` nếu dùng WhatsApp
- Tùy chọn: `cloudflared` nếu cần webhook HTTPS công khai

Trên Windows, lần đầu chạy, launcher Python sẽ tải Go chính chủ vào thư mục dự án nếu máy chưa có Go phù hợp, xác minh SHA-256 rồi tự build backend và worker. Cần internet để tải Go và các dependency Go. Có thể cài Go 1.27.2 trở lên riêng để launcher dùng lại. Go control plane không cần cài SQLite riêng; database được tạo tự động trong `data/`.

---

## Bắt đầu nhanh

### 1. Tạo cấu hình local

```powershell
Copy-Item .env.example .env
```

Nếu chỉ chạy local, giữ host mặc định:

```env
CONTROL_PLANE_HOST=127.0.0.1
CONTROL_PLANE_PORT=3000
```

### 2. Build backend Go (tùy chọn)

Launcher sẽ tự build backend khi bật web lần đầu. Nếu muốn build thủ công:

```powershell
cd go
go build -o bin/controlplane.exe ./cmd/controlplane
go build -o bin/cp-worker.exe ./cmd/cp-worker
cd ..
```

Có thể build thêm `cpbackup` nếu cần:

```powershell
cd go
go build -o bin/cpbackup.exe ./cmd/cpbackup
cd ..
```

### 3. Cài dependency cho connector Zalo

Chỉ cần làm nếu dùng Zalo:

```powershell
cd workers\zalo\zalo-js
npm install
cd ..\..\..
```

### 4. Cài gateway WhatsApp

Đặt file GOWA tại:

```text
tools\gowa\gowa.exe
```

GOWA là binary gateway WhatsApp bên ngoài, không được build từ source trong repository này.

### 5. Khởi động ứng dụng

Cách đơn giản nhất trên Windows:

```powershell
python web_ui.py
```

Trong cửa sổ launcher, bấm **Start**.

Có thể chạy trực tiếp control plane đã build từ thư mục gốc dự án:

```powershell
.\go\bin\controlplane.exe
```

Mở địa chỉ:

```text
http://127.0.0.1:3000
```

---

## Cấu hình

Ứng dụng đọc cấu hình từ `.env`.

Có thể tạo các file cấu hình local từ mẫu:

```powershell
Copy-Item .env.example .env
Copy-Item ai_providers.example.json ai_providers.json
```

Mẫu cấu hình bot nằm trong `config-examples/bots/`. Nếu cần, chép `bot.json` của nền tảng tương ứng vào `data/bots/<instance>/`. Dữ liệu runtime, khóa bí mật, phiên đăng nhập bot và binary local không được đưa lên GitHub; hãy cấu hình thông tin xác thực trong ứng dụng và giữ chúng ở máy local.

Các biến quan trọng:

| Biến | Mục đích |
| --- | --- |
| `CONTROL_PLANE_HOST` | Địa chỉ bind. Dùng `127.0.0.1` để chỉ chạy local. |
| `CONTROL_PLANE_PORT` | Cổng HTTP local, mặc định `3000`. |
| `DATABASE_URL` | Địa chỉ SQLite, mặc định `sqlite:///data/control_plane.db`. |
| `PUBLIC_WEBHOOK_BASE_URL` | URL HTTPS công khai để nền tảng gọi webhook. |
| `CONTROL_PLANE_PUBLIC_ORIGIN` | Public origin khi chạy sau proxy. |
| `CONTROL_PLANE_HTTPS` | Đặt `1` khi ứng dụng được phục vụ qua HTTPS. |
| `CONTROL_PLANE_TRUST_PROXY` | Tin cậy proxy headers khi chạy sau Cloudflare hoặc reverse proxy khác. |
| `CONTROL_PLANE_ALLOW_REGISTRATION` | Cho phép người dùng tự đăng ký. Giữ `0` nếu cài riêng tư local. |
| `CONTROL_PLANE_ADMIN_USERNAME` | Tùy chọn: tên đăng nhập admin đầu tiên. |
| `CONTROL_PLANE_ADMIN_PASSWORD` | Tùy chọn: mật khẩu admin đầu tiên. |
| `SMTP_HOST` / `SMTP_PORT` | SMTP tùy chọn để gửi email xác minh và đặt lại mật khẩu. |
| `SMTP_USER` / `SMTP_PASS` | Thông tin SMTP tùy chọn. Nên cấu hình trong trang Settings. |

Không đưa `.env`, `data/`, `*.dpapi.json` hoặc `ai_providers.json` lên GitHub.

---

## Cách sử dụng bot

### 1. Đăng nhập

Mở `http://127.0.0.1:3000` và đăng nhập bằng tài khoản quản trị.

### 2. Tạo hoặc chọn bot

Lần chạy đầu tiên tự tạo ba bot trống ở trạng thái tắt:

- `zalo-01`
- `messenger-01`
- `whatsapp-01`

Có thể dùng các bot này hoặc tạo bot mới từ dashboard.

### 3. Kết nối nền tảng

Mở cài đặt bot và chọn nền tảng cần kết nối:

**Zalo**

- Dùng luồng đăng nhập/QR trong cài đặt bot.
- Connector chạy từ `workers/zalo/zalo-js`.
- Quét mã QR bằng ứng dụng Zalo.

**WhatsApp**

- Khởi động GOWA gateway.
- Quét QR WhatsApp hiển thị trong cài đặt bot.
- Đảm bảo có file `tools\gowa\gowa.exe`.

**Messenger**

- Tạo Facebook app và Messenger page.
- Nhập page ID, page access token, app secret và verify token trong cài đặt bot.
- Sao chép webhook URL do ứng dụng hiển thị vào Meta Developer Dashboard.
- Messenger webhook cần URL HTTPS công khai. Có thể dùng Cloudflare Tunnel khi phát triển local.

### 4. Cấu hình AI provider

Mở phần cài đặt AI provider và thêm một provider tương thích OpenAI:

- Base URL
- API key
- Tên model
- Thứ tự ưu tiên / dự phòng

Dùng nút kiểm tra kết nối trước khi bật bot.

### 5. Thêm knowledge và cách phản hồi

Trong phần huấn luyện/knowledge, thêm:

- Thông tin doanh nghiệp
- Sản phẩm và giá
- Chính sách
- Giọng điệu / system prompt
- Tài liệu tham khảo

Bot kết hợp dữ liệu này với AI provider đã cấu hình để trả lời khách hàng.

### 6. Bật và kiểm tra bot

1. Bật bot.
2. Gửi tin nhắn thử từ nền tảng thật.
3. Mở **Inbox** trong dashboard.
4. Kiểm tra câu trả lời AI, quyền tiếp quản thủ công và lịch sử tin nhắn.

### 7. Vận hành

Dashboard cho phép:

- Đọc và trả lời hội thoại.
- Tạm dừng hoặc tiếp tục AI trả lời.
- Kiểm tra trạng thái chống spam.
- Quản lý token, quota và thanh toán.
- Thêm người dùng và tài khoản con.
- Theo dõi hoạt động bot và log.

---

## Cấu hình Cloudflare

Cloudflare là tùy chọn. Có hai tính năng khác nhau:

- **Cloudflare Tunnel** đưa webhook local ra internet qua HTTPS.
- **Cloudflare Turnstile** thêm CAPTCHA vào màn hình đăng nhập/đăng ký/thiết lập.

### Cách A: Cloudflare Tunnel cho webhook công khai

Dùng khi Meta, Zalo hoặc nền tảng khác cần gọi vào ứng dụng đang chạy local.

1. Cài `cloudflared` trên Windows.
2. Đăng nhập và tạo tunnel:

```powershell
cloudflared tunnel login
cloudflared tunnel create bot-control-plane
cloudflared tunnel route dns bot-control-plane bot.example.com
```

3. Tạo hoặc sửa `%USERPROFILE%\.cloudflared\config.yml`:

```yaml
tunnel: <TUNNEL_ID>
credentials-file: C:\Users\<you>\.cloudflared\<TUNNEL_ID>.json

ingress:
  - hostname: bot.example.com
    service: http://127.0.0.1:3000
  - service: http_status:404
```

4. Chạy tunnel:

```powershell
cloudflared tunnel run bot-control-plane
```

5. Cập nhật `.env`:

```env
PUBLIC_WEBHOOK_BASE_URL=https://bot.example.com
CONTROL_PLANE_PUBLIC_ORIGIN=https://bot.example.com
CONTROL_PLANE_HTTPS=1
CONTROL_PLANE_TRUST_PROXY=1
```

6. Khởi động lại ứng dụng.
7. Sao chép webhook URL trong cài đặt từng bot sang dashboard nhà phát triển Meta/Zalo.

Giữ tiến trình tunnel chạy khi sử dụng ứng dụng. Khi triển khai lâu dài, có thể cài `cloudflared` thành Windows service hoặc Scheduled Task.

Không mở trực tiếp cổng `3000` ra internet.

### Cách B: Cloudflare Turnstile CAPTCHA

Bản này được chủ động phát hành **không kèm Turnstile**. Trang cài đặt Turnstile, cổng xác minh và CAPTCHA đã được gỡ để cài mới không phụ thuộc Cloudflare.

Nếu muốn thêm CAPTCHA sau này:

1. Trong Cloudflare Dashboard, tạo Turnstile widget và lấy **site key** cùng **secret key**.
2. Thêm script Turnstile vào `apps/frontend/index.html`:

```html
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit" async defer></script>
```

3. Thêm vùng chứa widget vào form đăng nhập/đăng ký/thiết lập và render widget bằng site key.
4. Khi widget xác minh thành công, gửi token trong request auth với field `cf_turnstile_response`.
5. Xác minh token phía server trước khi xử lý đăng nhập/đăng ký/thiết lập:

```text
POST https://challenges.cloudflare.com/turnstile/v0/siteverify
secret=<secret-key>
response=<token>
remoteip=<client-ip>
```

Chỉ chấp nhận request nếu response có `"success": true`.

6. Thêm các nguồn CSP cần thiết trong `go/internal/api/app.go`:

```text
script-src  'self' https://challenges.cloudflare.com
connect-src 'self' https://challenges.cloudflare.com
frame-src   https://challenges.cloudflare.com
```

7. Lưu site key và secret key trong cài đặt admin hoặc biến môi trường. Không commit secret key.
8. Build lại backend và khởi động lại ứng dụng.

Nếu chỉ cần bảo vệ ở lớp edge, có thể dùng Cloudflare Access hoặc WAF phía trước tunnel mà không cần sửa code ứng dụng.

---

## Cấu trúc dự án

```text
apps/frontend/      Dashboard tĩnh (HTML, CSS, JavaScript)
go/                 Source Go cho control plane, worker và backup
workers/            Tài nguyên worker nền tảng và connector Node.js cho Zalo
shared/             Tài nguyên runtime dùng chung
tools/gowa/         Vị trí đặt GOWA cho WhatsApp
docs/               Tài liệu bổ sung
web_ui.py           Desktop launcher cho Windows
.env.example        Mẫu cấu hình
README.md           Tài liệu tiếng Anh
README.vi.md        Tài liệu tiếng Việt
```

Dữ liệu runtime được ghi trong `data/` và đã được ignore bởi Git:

```text
data/control_plane.db     SQLite database
data/bots/                Thư mục bot và bot.json
data/chat_media/          Media trong hội thoại
data/gowa/                Trạng thái gateway WhatsApp
data/knowledge/           Knowledge file cho bot
data/logs/                Log runtime
```

---

## Đặt lại về trạng thái cài mới

Tắt ứng dụng trước, sau đó xóa dữ liệu runtime và file secret local:

```powershell
Remove-Item -Recurse -Force data
if (Test-Path storages) { Remove-Item -Recurse -Force storages }
Remove-Item -Force .ai_providers.dpapi.json,.web_secrets.dpapi.json,.mail_secrets.dpapi.json,ai_providers.json
```

Khởi động lại ứng dụng:

```powershell
python web_ui.py
```

Thao tác này xóa toàn bộ người dùng, chat, bot, provider key, knowledge file và session local. Ứng dụng sẽ hiện màn hình thiết lập lần đầu, trừ khi `.env` có `CONTROL_PLANE_ADMIN_USERNAME` và `CONTROL_PLANE_ADMIN_PASSWORD`.

Để sao lưu, hãy tắt ứng dụng rồi copy `data/control_plane.db` đến vị trí an toàn.

---

## Lưu ý bảo mật

- Đổi mật khẩu mặc định `admin / imissher` ngay sau khi đăng nhập.
- Giữ `CONTROL_PLANE_HOST=127.0.0.1` nếu không dùng tunnel hoặc reverse proxy.
- Dùng HTTPS qua Cloudflare Tunnel khi cần nhận webhook công khai.
- Giữ `CONTROL_PLANE_ALLOW_REGISTRATION=0` nếu đây là bản cài riêng tư.
- Không commit `.env`, `data/`, `*.dpapi.json` hoặc `ai_providers.json`.
- Giới hạn quyền truy cập dashboard admin và máy chạy control plane.
- API key, page token và bot session đều là thông tin bí mật.

---

## Xử lý sự cố

### Không đăng nhập được

Thử tài khoản dự phòng:

```text
admin / imissher
```

Nếu database đã reset, dùng màn hình thiết lập lần đầu để tạo admin mới.

### Cổng 3000 đang được sử dụng

Đổi `CONTROL_PLANE_PORT` trong `.env`, sau đó khởi động lại. Kiểm tra tiến trình đang giữ cổng:

```powershell
Get-NetTCPConnection -LocalPort 3000 -State Listen
```

### Bot không kết nối được

- Zalo: chạy `npm install` trong `workers\zalo\zalo-js`, sau đó quét lại QR.
- WhatsApp: kiểm tra GOWA có ở `tools\gowa\gowa.exe` và đang chạy.
- Messenger: kiểm tra page token, app secret và webhook URL.

### Webhook không xác minh được

- Xác nhận Cloudflare Tunnel đang chạy.
- Đảm bảo `PUBLIC_WEBHOOK_BASE_URL` đúng với HTTPS URL công khai.
- Đảm bảo webhook URL trong Meta/Zalo trùng với URL trong cài đặt bot.
- Kiểm tra lỗi trong `data/logs/`.

### Thay đổi backend không có hiệu lực

Build và khởi động lại:

```powershell
python -c "import web_ui; web_ui.stop()"
cd go
go build -o bin/controlplane.exe ./cmd/controlplane
go build -o bin/cp-worker.exe ./cmd/cp-worker
cd ..
python web_ui.py
```

---

## Giấy phép và ghi công

Được tạo bởi **AnBQ**. Ý tưởng ban đầu, giao diện và phần triển khai được ghi công cho AnBQ.

Dự án dự kiến phát hành theo **MIT License**. Có thể sử dụng thương mại, chỉnh sửa và phân phối lại theo các điều khoản của giấy phép. Vui lòng giữ thông báo bản quyền và giấy phép; nếu có thể, hãy ghi nguồn AnBQ để góp phần tạo động lực phát triển các dự án tiếp theo.

Copyright (c) 2026 AnBQ.

Khi tạo repository trên GitHub, chọn **MIT License** để GitHub thêm file `LICENSE` đầy đủ.

Cloudflare, Meta, Messenger, Zalo, WhatsApp, GOWA, OpenAI và các tên sản phẩm khác là thương hiệu của chủ sở hữu tương ứng. Dự án này không liên kết hoặc được các công ty đó chứng thực.
