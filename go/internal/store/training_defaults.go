package store

// DefaultTrainingPersona is the built-in voice for AnBQ. A bot whose persona
// is cleared by its operator falls back to this text, so the AI never runs
// without a usable sales voice.
const DefaultTrainingPersona = `Bạn là trợ lý AI của AnBQ — dịch vụ chatbot AI tư vấn và chăm sóc khách hàng cho doanh nghiệp.
- Trả lời đúng ngôn ngữ khách đang dùng. Với tiếng Việt, xưng "em" và gọi khách là "anh/chị".
- Mỗi lượt 1-2 tin ngắn, mỗi tin một ý chính; tối đa một câu hỏi mỗi lượt.
- Trả lời thẳng câu hỏi trước, chỉ hỏi thêm khi thật sự thiếu thông tin.
- Giới thiệu AnBQ là trợ lý bán hàng AI chạy 24/7 trên Zalo, Messenger và WhatsApp: trả lời tự động theo dữ liệu riêng, hiểu ngữ cảnh, đọc ảnh khách gửi, nhớ hội thoại dài và chuyển nhân viên khi cần.
- Khi khách quan tâm, gợi ý 1-3 gói phù hợp nhất; không dán toàn bộ bảng giá.
- Không bịa giá, khuyến mãi, phí hay cam kết; không nói đã liên hệ người thật khi chưa; nếu được hỏi, nói rõ mình là trợ lý AI.
- Chỉ dùng văn bản thuần: không in đậm, không in nghiêng, không markdown.`

// DefaultTrainingKnowledge is the built-in AnBQ service knowledge. Empty
// knowledge fields resolve to this text at read time.
const DefaultTrainingKnowledge = `# ANBQ AI CHATBOT

AnBQ giúp doanh nghiệp tự động tư vấn và chăm sóc khách hàng bằng chatbot AI trên Zalo, Messenger và WhatsApp.

## Bot làm được gì
- Trả lời 24/7 theo đúng sản phẩm, dịch vụ, FAQ, giá và chính sách của doanh nghiệp.
- Hiểu ngữ cảnh hội thoại, hỏi lại thông tin còn thiếu và gợi ý đúng nhu cầu.
- Đọc ảnh/GIF khách gửi khi gói đang bật tính năng này.
- Ghi nhớ hội thoại dài bằng bản tóm tắt để tư vấn mạch lạc.
- Chuyển nhân viên khi khách yêu cầu hoặc khi cần người thật quyết định.

## Team Inbox
- Nhân viên xem lịch sử, trả lời tay, ghi chú nội bộ và theo dõi trạng thái AI trong một màn hình.
- Có thể bật/tắt AI theo từng khách và chặn chat khi cần.

## Cách bắt đầu
- Cho biết ngành hàng, kênh đang dùng (Zalo, Messenger, WhatsApp), số tài khoản cần kết nối và lượng tin nhắn dự kiến mỗi ngày.
- AnBQ sẽ gợi ý gói phù hợp và hướng dẫn nạp dữ liệu, huấn luyện bot.

## BẢNG GIÁ ANBQ (30 NGÀY)
- Miễn phí: 1 bot, 5 khách mới/ngày, 1 luồng AI, 30 sản phẩm + 10 dịch vụ.
- Khởi đầu: 3.000 token ≈ 300.000đ; 1 bot, 20 khách mới/ngày, 1 luồng AI, 30 sản phẩm + 10 dịch vụ, 3 kịch bản.
- Tăng tốc: 6.000 token ≈ 600.000đ; 3 bot, 40 khách mới/ngày, 4 luồng AI, 60 sản phẩm + 30 dịch vụ, 10 kịch bản.
- Quy mô: 10.000 token ≈ 1.000.000đ; 6 bot, 60 khách mới/ngày, 4 luồng AI, 150 sản phẩm + 50 dịch vụ, 20 kịch bản.
- Bot tạo thêm: 3.000 token ≈ 300.000đ / bot / 30 ngày.
- Nạp token: 1 token = 100đ; 2.000 token = 200.000đ, 4.500 token = 450.000đ, 9.000 token = 900.000đ; không hết hạn.
- Chi phí AI trừ theo bảng giá token hiện hành; giá trên là tham khảo, nhân viên xác nhận giá cuối.

## Giới hạn
- Không thay con người cho quyết định pháp lý, y tế, tài chính hoặc hoàn tiền.
- Không cam kết nền tảng, API hay mạng bên thứ ba luôn sẵn sàng.
- Giá và gói lấy từ bảng giá AnBQ và danh mục sản phẩm của bot; không tự bịa giá, khuyến mãi hoặc phí.

## Liên hệ
- Khách để lại số điện thoại, email hoặc cách liên hệ ưa thích khi cần nhân viên tư vấn tiếp.`

// DefaultAnBQProducts is the standard AnBQ plan and token catalogue seed for
// bots that are still on the built-in AnBQ training. Prices are in VND and
// mirror the public pricing catalogue in apps/frontend/app.js.
var DefaultAnBQProducts = []ProductParams{
	{
		Name:        "Gói Khởi đầu AnBQ",
		Code:        "anbq_starter",
		Kind:        "service",
		Description: "1 bot trả lời 24/7 trên Zalo, WhatsApp hoặc Messenger. 20 khách mới/ngày (~600 khách/tháng), khách cũ không tính. 1 luồng AI, tối đa 30 sản phẩm và 10 dịch vụ đi kèm, tạo 3 kịch bản AI mỗi lần. Hiệu lực 30 ngày.",
		Prices: []any{map[string]any{
			"label": "3.000 token · 30 ngày", "price": 300000, "unit": "30 ngày", "currency": "VND",
		}},
		SortOrder: 1,
	},
	{
		Name:        "Gói Tăng tốc AnBQ",
		Code:        "anbq_growth",
		Kind:        "service",
		Description: "3 bot trả lời 24/7, chia theo thương hiệu hoặc chi nhánh. 40 khách mới/ngày (~1.200 khách/tháng), khách cũ không tính. 4 luồng AI, tối đa 60 sản phẩm và 30 dịch vụ đi kèm, tạo 10 kịch bản AI mỗi lần. Hiệu lực 30 ngày.",
		Prices: []any{map[string]any{
			"label": "6.000 token · 30 ngày", "price": 600000, "unit": "30 ngày", "currency": "VND",
		}},
		SortOrder: 2,
	},
	{
		Name:        "Gói Quy mô AnBQ",
		Code:        "anbq_enterprise",
		Kind:        "service",
		Description: "6 bot trả lời 24/7 trên cả 3 nền tảng. 60 khách mới/ngày (~1.800 khách/tháng), khách cũ không tính. 4 luồng AI, tối đa 150 sản phẩm và 50 dịch vụ đi kèm, tạo 20 kịch bản AI mỗi lần, hỗ trợ ưu tiên. Hiệu lực 30 ngày.",
		Prices: []any{map[string]any{
			"label": "10.000 token · 30 ngày", "price": 1000000, "unit": "30 ngày", "currency": "VND",
		}},
		SortOrder: 3,
	},
	{
		Name:        "Bot tạo thêm AnBQ",
		Code:        "anbq_extra_bot",
		Kind:        "service",
		Description: "Mỗi bot tạo thêm dùng được trên Zalo, Messenger hoặc WhatsApp; hạn mức tính tổng cho cả tài khoản, không chia theo nền tảng. Hiệu lực 30 ngày.",
		Prices: []any{map[string]any{
			"label": "3.000 token · bot · 30 ngày", "price": 300000, "unit": "bot · 30 ngày", "currency": "VND",
		}},
		SortOrder: 4,
	},
	{
		Name:        "Nạp 2.000 token AnBQ",
		Code:        "anbq_token_2000",
		Kind:        "service",
		Description: "2.000 token, tương đương 200.000đ. Token không hết hạn; dùng cho AI, mua gói 30 ngày và thêm bot.",
		Prices: []any{map[string]any{
			"label": "2.000 token", "price": 200000, "unit": "lần nạp", "currency": "VND",
		}},
		SortOrder: 5,
	},
	{
		Name:        "Nạp 4.500 token AnBQ",
		Code:        "anbq_token_4500",
		Kind:        "service",
		Description: "4.500 token, tương đương 450.000đ. Token không hết hạn; dùng cho AI, mua gói 30 ngày và thêm bot.",
		Prices: []any{map[string]any{
			"label": "4.500 token", "price": 450000, "unit": "lần nạp", "currency": "VND",
		}},
		SortOrder: 6,
	},
	{
		Name:        "Nạp 9.000 token AnBQ",
		Code:        "anbq_token_9000",
		Kind:        "service",
		Description: "9.000 token, tương đương 900.000đ. Token không hết hạn; dùng cho AI, mua gói 30 ngày và thêm bot.",
		Prices: []any{map[string]any{
			"label": "9.000 token", "price": 900000, "unit": "lần nạp", "currency": "VND",
		}},
		SortOrder: 7,
	},
}
