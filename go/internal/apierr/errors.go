// Package apierr holds the error envelope contract from errors.py.
package apierr

import "fmt"

type Spec struct {
	Code      string
	HTTP      int
	Retryable bool
	Message   string
}

type Error struct {
	Spec   Spec
	Detail map[string]any
	Hint   string
}

func (e *Error) Error() string { return e.Spec.Message }

func (e *Error) Body() map[string]any {
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	payload := map[string]any{
		"error": map[string]any{
			"code":      e.Spec.Code,
			"message":   e.Spec.Message,
			"detail":    detail,
			"retryable": e.Spec.Retryable,
		},
	}
	if e.Hint != "" {
		payload["error"].(map[string]any)["hint"] = e.Hint
	}
	return payload
}

var registry = map[string]Spec{}

func register(code string, http int, retryable bool, message string) Spec {
	spec := Spec{Code: code, HTTP: http, Retryable: retryable, Message: message}
	registry[code] = spec
	return spec
}

func Raise(code string, detail map[string]any) *Error {
	spec, ok := registry[code]
	if !ok {
		spec = registry["INTERNAL_ERROR"]
	}
	return &Error{Spec: spec, Detail: detail}
}

func Get(code string) Spec {
	if spec, ok := registry[code]; ok {
		return spec
	}
	return registry["INTERNAL_ERROR"]
}

func Unexpected(err error) *Error {
	detail := map[string]any{"type": "INTERNAL_ERROR"}
	if err != nil {
		detail["type"] = fmt.Sprintf("%T", err)
	}
	return Raise("INTERNAL_ERROR", detail)
}

var (
	ValidationPlatformInvalid         = register("VALIDATION_PLATFORM_INVALID", 400, false, "Nền tảng không hợp lệ. Chỉ nhận zalo, messenger hoặc whatsapp.")
	ValidationNameInvalid             = register("VALIDATION_NAME_INVALID", 400, false, "Tên bot không hợp lệ. Tên phải có từ 1 đến 60 ký tự sau khi bỏ khoảng trắng thừa.")
	ValidationInstanceIDInvalid       = register("VALIDATION_INSTANCE_ID_INVALID", 400, false, "Mã instance sai định dạng. Mã chỉ gồm chữ thường và số, cách nhau bằng dấu gạch ngang.")
	ValidationTransportMismatch       = register("VALIDATION_TRANSPORT_MISMATCH", 400, false, "Transport không khớp nền tảng đã chọn.")
	ValidationProviderPriorityInvalid = register("VALIDATION_PROVIDER_PRIORITY_INVALID", 400, false, "Thứ tự provider không hợp lệ. Mỗi provider phải tồn tại và không được trùng.")
	ValidationBodyInvalid             = register("VALIDATION_BODY_INVALID", 400, false, "Dữ liệu gửi lên không hợp lệ. Kiểm tra lại thông tin rồi thử lại.")
	ValidationBodyTooLong             = register("VALIDATION_BODY_TOO_LONG", 400, false, "Nội dung tin nhắn vượt quá giới hạn cho phép.")
	ValidationBodyEmpty               = register("VALIDATION_BODY_EMPTY", 400, false, "Tin nhắn phải có nội dung hoặc kèm theo một ảnh.")
	ValidationCursorInvalid           = register("VALIDATION_CURSOR_INVALID", 400, false, "Cursor sự kiện không hợp lệ. Dùng Last-Event-ID hoặc last_event_id là số nguyên không âm.")
	CursorAhead                       = register("CURSOR_AHEAD", 409, false, "Cursor sự kiện vượt quá sự kiện hiện có; hãy tải lại snapshot rồi kết nối lại.")
	TooManyStreams                    = register("SSE_TOO_MANY_STREAMS", 429, true, "Bạn đang mở quá nhiều kết nối sự kiện. Đóng bớt tab rồi thử lại.")
	ServiceUnavailable                = register("SERVICE_UNAVAILABLE", 503, true, "Dịch vụ tạm thời không sẵn sàng. Thử lại sau.")
	MediaInvalid                      = register("MEDIA_INVALID", 400, false, "Ảnh không hợp lệ hoặc vượt quá giới hạn 12 MB.")
	MediaTooLarge                     = register("MEDIA_TOO_LARGE", 413, false, "Tệp đính kèm vượt quá giới hạn tải xuống cho phép.")
	MediaNotFound                     = register("MEDIA_NOT_FOUND", 404, false, "Không tìm thấy ảnh đính kèm.")
	ConversationNotFound              = register("CONVERSATION_NOT_FOUND", 404, false, "Không tìm thấy hội thoại này.")
	MessageNotFound                   = register("MESSAGE_NOT_FOUND", 404, false, "Không tìm thấy tin nhắn này.")
	ProviderNotFound                  = register("PROVIDER_NOT_FOUND", 404, false, "Không tìm thấy provider này.")
	Unauthorized                      = register("UNAUTHORIZED", 401, false, "Chưa xác thực.")
	AuthRequired                      = register("AUTH_REQUIRED", 401, false, "Cần đăng nhập để tiếp tục.")
	AuthInvalid                       = register("AUTH_INVALID", 401, false, "Tên đăng nhập hoặc mật khẩu không đúng.")
	AuthPasswordInvalid               = register("AUTH_PASSWORD_INVALID", 401, false, "Mật khẩu hiện tại không đúng.")
	AuthRateLimited                   = register("AUTH_RATE_LIMITED", 429, true, "Sai tên đăng nhập hoặc mật khẩu quá nhiều lần. Thử lại sau 5 phút.")
	AuthLocked                        = register("AUTH_LOCKED", 423, true, "Tài khoản tạm khóa do sai mật khẩu quá nhiều lần. Thử lại sau 5 giờ.")
	AuthLockedPermanent               = register("AUTH_LOCKED_PERMANENT", 423, false, "Tài khoản đã bị khóa vĩnh viễn. Liên hệ quản trị viên để mở khóa.")
	AuthDisabled                      = register("AUTH_DISABLED", 401, false, "Tài khoản đã bị khóa.")
	ProxyRequired                     = register("PROXY_REQUIRED", 428, false, "Cần chọn proxy đã xác minh trước khi tạo hoặc chạy bot.")
	ProxyCheckFailed                  = register("PROXY_CHECK_FAILED", 400, false, "Không kết nối được proxy. Kiểm tra lại host, cổng, tài khoản và mật khẩu.")
	ProxyNotFound                     = register("PROXY_NOT_FOUND", 404, false, "Không tìm thấy proxy.")
	ProxyInUse                        = register("PROXY_IN_USE", 409, false, "Proxy đang được bot sử dụng.")
	DeviceRequired                    = register("DEVICE_REQUIRED", 400, false, "Thiết bị chưa được xác thực. Hãy tải lại trang và đăng nhập lại.")
	SessionDeviceMismatch             = register("SESSION_DEVICE_MISMATCH", 401, false, "Phiên đăng nhập không khớp với thiết bị này. Hãy đăng nhập lại.")
	SessionRevoked                    = register("SESSION_REVOKED", 401, false, "Phiên đăng nhập đã bị đăng xuất. Hãy đăng nhập lại.")
	SessionExpired                    = register("SESSION_EXPIRED", 401, false, "Phiên đăng nhập đã hết hạn. Hãy đăng nhập lại.")
	SessionTicketInvalid              = register("SESSION_TICKET_INVALID", 401, false, "Liên kết phiên không hợp lệ hoặc đã hết hạn.")
	SessionNotFound                   = register("SESSION_NOT_FOUND", 404, false, "Không tìm thấy phiên đăng nhập này.")
	RegistrationDisabled              = register("REGISTRATION_DISABLED", 403, false, "Tự đăng ký đang tắt. Hãy liên hệ quản trị viên để được cấp tài khoản.")
	RegistrationRateLimited           = register("REGISTRATION_RATE_LIMITED", 429, true, "Mỗi địa chỉ IP chỉ được tạo 1 tài khoản trong 24 giờ. Vui lòng thử lại sau.")
	SetupRequired                     = register("SETUP_REQUIRED", 428, false, "Chưa có tài khoản. Hãy tạo tài khoản quản trị đầu tiên.")
	SetupAlreadyCompleted             = register("SETUP_ALREADY_COMPLETED", 409, false, "Hệ thống đã có tài khoản. Hãy đăng nhập.")
	Forbidden                         = register("FORBIDDEN", 403, false, "Bạn không có quyền thực hiện thao tác này.")
	UserDisabled                      = register("USER_DISABLED", 401, false, "Tài khoản đã bị khóa.")
	UserNotFound                      = register("USER_NOT_FOUND", 404, false, "Không tìm thấy tài khoản này.")
	UsernameTaken                     = register("USERNAME_TAKEN", 409, false, "Tên đăng nhập đã được dùng. Chọn tên khác.")
	UsernameInvalid                   = register("USERNAME_INVALID", 400, false, "Tên đăng nhập không hợp lệ. Chỉ dùng chữ thường và số, 3-24 ký tự.")
	PasswordInvalid                   = register("PASSWORD_INVALID", 400, false, "Mật khẩu phải có 8-128 ký tự, không chứa tên đăng nhập và không nằm trong danh sách mật khẩu phổ biến.")
	PasswordWeak                      = register("PASSWORD_WEAK", 400, false, "Mật khẩu quá yếu hoặc chứa tên đăng nhập. Hãy chọn mật khẩu khác.")
	EmailInvalid                      = register("EMAIL_INVALID", 400, false, "Email không hợp lệ.")
	EmailTaken                        = register("EMAIL_TAKEN", 409, false, "Email này đã được dùng cho tài khoản khác.")
	EmailRequired                     = register("EMAIL_REQUIRED", 400, false, "Tài khoản chưa có email. Thêm email trong trang Tài khoản trước.")
	EmailTokenInvalid                 = register("EMAIL_TOKEN_INVALID", 400, false, "Liên kết không hợp lệ hoặc đã hết hạn. Hãy yêu cầu gửi lại mail.")
	EmailRateLimited                  = register("EMAIL_RATE_LIMITED", 429, true, "Bạn yêu cầu gửi mail quá nhiều lần. Thử lại sau 10 phút.")
	MailNotConfigured                 = register("MAIL_NOT_CONFIGURED", 503, false, "Hệ thống chưa cấu hình gửi mail (SMTP_USER/SMTP_PASS). Liên hệ quản trị viên.")
	MailSendFailed                    = register("MAIL_SEND_FAILED", 502, true, "Không gửi được mail. Thử lại sau.")
	MailQuotaExceeded                 = register("MAIL_QUOTA_EXCEEDED", 429, true, "Đã đạt giới hạn mail gửi trong ngày. Thử lại vào ngày mai hoặc tăng giới hạn trong Cài đặt.")
	LastAdmin                         = register("LAST_ADMIN", 409, false, "Không thể bỏ quyền hoặc khóa quản trị viên cuối cùng.")
	UserHasBots                       = register("USER_HAS_BOTS", 409, false, "Tài khoản còn sở hữu bot. Hãy chuyển bot hoặc khóa tài khoản thay vì xóa.")
	BotMustStop                       = register("BOT_MUST_STOP", 409, false, "Bot đang chạy. Hãy dừng bot trước khi chuyển quyền sở hữu.")
	CSRFInvalid                       = register("CSRF_INVALID", 403, false, "Thiếu hoặc sai CSRF token.")
	OriginNotAllowed                  = register("ORIGIN_NOT_ALLOWED", 403, false, "Yêu cầu từ nguồn khác bị từ chối.")
	WebhookSignatureInvalid           = register("WEBHOOK_SIGNATURE_INVALID", 401, false, "Chữ ký webhook sai nên yêu cầu bị từ chối. Không có dữ liệu nào được tạo.")
	ForbiddenScope                    = register("FORBIDDEN_SCOPE", 403, false, "Bạn không có quyền thực hiện thao tác này.")
	PermanentBlockAdminOnly           = register("PERMANENT_BLOCK_ADMIN_ONLY", 403, false, "Khách bị plugin chặn vĩnh viễn; chỉ quản trị viên bỏ chặn được ở Quản lý khách hàng.")
	BotNotFound                       = register("BOT_NOT_FOUND", 404, false, "Không tìm thấy bot này.")
	BotConfigNotFound                 = register("BOT_CONFIG_NOT_FOUND", 404, false, "Không tìm thấy cấu hình AI này.")
	BotConfigNameInvalid              = register("BOT_CONFIG_NAME_INVALID", 400, false, "Tên cấu hình phải có từ 1 đến 60 ký tự.")
	ConfigCopyOwnerMismatch           = register("CONFIG_COPY_OWNER_MISMATCH", 403, false, "Chỉ sao chép được cấu hình giữa các bot cùng tài khoản.")
	ValidationConfigSlot              = register("VALIDATION_CONFIG_SLOT", 400, false, "Cấu hình đích phải là Cấu hình 1, 2 hoặc 3.")
	ConfigCopyOverwriteRequired       = register("CONFIG_COPY_OVERWRITE_REQUIRED", 409, false, "Cấu hình đích đã có dữ liệu. Xác nhận ghi đè để tiếp tục.")
	ConfigCopySameTarget              = register("CONFIG_COPY_SAME_TARGET", 400, false, "Cấu hình nguồn và đích phải khác nhau.")
	PlanLimitProducts                 = register("PLAN_LIMIT_PRODUCTS", 409, false, "Gói hiện tại đã đạt giới hạn sản phẩm cho mỗi bot. Nâng gói để thêm sản phẩm.")
	PlanLimitAddons                   = register("PLAN_LIMIT_ADDONS", 409, false, "Gói hiện tại đã đạt giới hạn addon cho mỗi bot. Nâng gói để thêm addon.")
	PlanLimitProductAddons            = register("PLAN_LIMIT_PRODUCT_ADDONS", 409, false, "Mỗi sản phẩm chỉ được gắn tối đa 10 addon. Bỏ bớt addon rồi lưu lại.")
	SendRateLimited                   = register("SEND_RATE_LIMITED", 429, false, "Bạn đang gửi quá nhanh cho khách này. Tạm dừng gửi tay một lúc.")
	SendLocked                        = register("SEND_LOCKED", 423, false, "Chat với khách này đã bị khóa do gửi quá nhanh. Mở khóa trong Tài khoản.")
	SendGuardNotFound                 = register("SEND_GUARD_NOT_FOUND", 404, false, "Không tìm thấy khóa gửi tin này.")
	InstanceIDTaken                   = register("INSTANCE_ID_TAKEN", 409, false, "Mã instance đã tồn tại. Chọn mã khác.")
	BotAlreadyRunning                 = register("BOT_ALREADY_RUNNING", 409, false, "Bot đã đang khởi động, đang chạy hoặc đang dừng nên chưa thể bật lại.")
	BotActionPending                  = register("BOT_ACTION_PENDING", 409, true, "Bot đang xử lý một lệnh khác. Đợi lệnh đó xong rồi thử lại.")
	BotNotRunning                     = register("BOT_NOT_RUNNING", 409, false, "Bot chưa bật nên không thực hiện được thao tác này. Bật bot trước rồi thử lại.")
	BotBusy                           = register("BOT_BUSY", 409, false, "Bot đang xử lý tin nhắn nên chưa thể dừng ngay.")
	BotNotReady                       = register("BOT_NOT_READY", 409, false, "Bot chưa kết nối nền tảng nên không gửi được tin.")
	BotQuotaReached                   = register("BOT_QUOTA_REACHED", 409, false, "Tài khoản đã dùng hết số bot được cấp. Mua thêm bot với giá 300.000đ/bot hoặc liên hệ quản trị để tăng hạn mức.")
	BotExpired                        = register("BOT_EXPIRED", 409, false, "Bot đã hết hạn 30 ngày. Gia hạn trong Hạn mức bot rồi bật lại.")
	PlatformIdentityInUse             = register("PLATFORM_IDENTITY_IN_USE", 409, false, "Tài khoản nền tảng này đã được liên kết với một bot khác. Xóa bot đang giữ tài khoản hoặc liên hệ quản trị để giải phóng.")
	PlatformIdentityNotFound          = register("PLATFORM_IDENTITY_NOT_FOUND", 404, false, "Không tìm thấy định danh nền tảng này hoặc định danh đã được giải phóng.")
	BotCreateRateLimited              = register("BOT_CREATE_RATE_LIMITED", 429, true, "Bạn đã tạo quá nhiều bot trong một giờ. Thử lại sau.")
	BotConsentRequired                = register("BOT_CONSENT_REQUIRED", 400, false, "Bạn phải đọc và tích đủ các cam kết trước khi tạo bot. Tải lại trang và thử lại.")
	ScenarioLimitReached              = register("SCENARIO_LIMIT_REACHED", 409, false, "Thư viện kịch bản đã đạt giới hạn 300 mục. Xóa bớt để thêm mới.")
	LabelLimitReached                 = register("LABEL_LIMIT_REACHED", 409, false, "Đã đạt giới hạn 100 nhãn. Xóa bớt nhãn để thêm mới.")
	WriteRateLimited                  = register("WRITE_RATE_LIMITED", 429, true, "Bạn thao tác quá nhanh. Đợi vài giây rồi thử lại.")
	LabelSelectionLimit               = register("LABEL_SELECTION_LIMIT", 409, false, "Mỗi khách chỉ gắn tối đa 30 nhãn. Bỏ bớt nhãn rồi lưu lại.")
	AuthSubExpired                    = register("AUTH_SUB_EXPIRED", 401, false, "Tài khoản con đã hết 30 ngày và đang tạm dừng. Liên hệ quản trị để duyệt lại.")
	SubAccountLimit                   = register("SUB_ACCOUNT_LIMIT", 409, false, "Bạn đã dùng hết số tài khoản con được cấp.")
	SubAccountInvalid                 = register("SUB_ACCOUNT_INVALID", 400, false, "Thông tin tài khoản con không hợp lệ.")
	WindowExpired                     = register("WINDOW_EXPIRED", 409, false, "Đã quá 24 giờ kể từ tin cuối của khách; Messenger chỉ cho trả lời trong cửa sổ này.")
	SendUnsupportedContact            = register("SEND_UNSUPPORTED_CONTACT", 409, false, "Đây là hội thoại thông báo hệ thống của nền tảng nên không thể gửi tin nhắn.")
	ChatBlocked                       = register("CHAT_BLOCKED", 409, false, "Đang chặn chat với khách này — không nhận tin mới và không gửi được tin. Bỏ chặn trước khi nhắn.")
	InstanceLocked                    = register("INSTANCE_LOCKED", 409, true, "Instance đang có một tiến trình khác giữ. Đợi tiến trình đó kết thúc rồi thử lại.")
	SessionDirLocked                  = register("SESSION_DIR_LOCKED", 409, true, "Thư mục phiên đăng nhập đang được tiến trình khác dùng.")
	QRExpired                         = register("QR_EXPIRED", 410, true, "Mã QR đã hết hạn. Tạo mã QR mới để tiếp tục.")
	PortInUse                         = register("PORT_IN_USE", 409, false, "Cổng worker đang bị chiếm bởi tiến trình khác.")
	MessageNotFailed                  = register("MESSAGE_NOT_FAILED", 409, false, "Chỉ gửi lại được tin có trạng thái gửi lỗi.")
	MessageNotRevocable               = register("MESSAGE_NOT_REVOCABLE", 409, false, "Tin này không thể thu hồi với khách.")
	RevokeWindowExpired               = register("REVOKE_WINDOW_EXPIRED", 409, false, "Đã quá hạn thu hồi tin nhắn của WhatsApp.")
	MessageNotReactable               = register("MESSAGE_NOT_REACTABLE", 409, false, "Tin này không còn trên WhatsApp để thả cảm xúc.")
	InvalidEmoji                      = register("INVALID_EMOJI", 400, false, "Cảm xúc không hợp lệ hoặc quá dài.")
	ActionFailed                      = register("ACTION_FAILED", 502, true, "Không thực hiện được thao tác với WhatsApp. Thử lại sau.")
	ActionUnsupported                 = register("ACTION_UNSUPPORTED", 409, false, "Nền tảng này chưa hỗ trợ thao tác này.")
	DuplicateClientToken              = register("DUPLICATE_CLIENT_TOKEN", 409, false, "Mã client_token đã được dùng cho hội thoại khác.")
	ProviderAllDown                   = register("PROVIDER_ALL_DOWN", 503, true, "Không provider AI nào gọi được. Tin nhắn vẫn được giữ, thử lại sau.")
	ProductNotFound                   = register("PRODUCT_NOT_FOUND", 404, false, "Không tìm thấy sản phẩm này.")
	ScenarioNotFound                  = register("SCENARIO_NOT_FOUND", 404, false, "Không tìm thấy kịch bản này.")
	AnnouncementNotFound              = register("ANNOUNCEMENT_NOT_FOUND", 404, false, "Không tìm thấy thông báo này.")
	AnnouncementInvalid               = register("VALIDATION_ANNOUNCEMENT", 400, false, "Thông báo phải có tiêu đề, nội dung hoặc ảnh. Tiêu đề tối đa 120 ký tự và nội dung tối đa 4000 ký tự.")
	SpamBlockNotFound                 = register("SPAM_BLOCK_NOT_FOUND", 404, false, "Không tìm thấy trạng thái chống spam của khách này.")
	SpamPermanentAdminOnly            = register("SPAM_PERMANENT_ADMIN_ONLY", 403, false, "Cần quản trị viên mở khóa cho khách này.")
	ScenarioTitleInvalid              = register("VALIDATION_SCENARIO_TITLE", 400, false, "Tên kịch bản phải có từ 1 đến 120 ký tự.")
	ScenarioBodyInvalid               = register("VALIDATION_SCENARIO_BODY", 400, false, "Nội dung tin nhắn nhanh phải có từ 1 đến 4000 ký tự.")
	ScenarioTrainingEmpty             = register("SCENARIO_TRAINING_EMPTY", 400, false, "Chưa có dữ liệu huấn luyện để AI tạo kịch bản. Nhập huấn luyện cho ít nhất một bot trước.")
	ScenarioGenerationInvalid         = register("SCENARIO_GENERATION_INVALID", 502, true, "AI chưa trả về đủ 20 kịch bản hợp lệ. Thử tạo lại.")
	DailyCheckinUnavailable           = register("DAILY_CHECKIN_UNAVAILABLE", 409, false, "Hôm nay bạn đã điểm danh hoặc tài khoản không còn dùng gói miễn phí.")
	FeatureNotFound                   = register("FEATURE_NOT_FOUND", 404, false, "Không tìm thấy plugin tính năng này.")
	FeatureAlwaysOn                   = register("FEATURE_ALWAYS_ON", 409, false, "Plugin này luôn bật để bảo vệ bot và không thể tắt.")
	LabelNotFound                     = register("LABEL_NOT_FOUND", 404, false, "Không tìm thấy nhãn này.")
	LabelLocked                       = register("LABEL_LOCKED", 409, false, "Nhãn “Đơn đã hoàn thành” là nhãn hệ thống, không thể sửa hoặc xóa.")
	LabelNameInvalid                  = register("LABEL_NAME_INVALID", 400, false, "Tên nhãn phải có từ 1 đến 40 ký tự.")
	LabelNameExists                   = register("LABEL_NAME_EXISTS", 409, false, "Tên nhãn này đã tồn tại. Chọn tên khác.")
	BookingNotFound                   = register("BOOKING_NOT_FOUND", 404, false, "Không tìm thấy lịch hẹn này.")
	BookingNotResumable               = register("BOOKING_NOT_RESUMABLE", 409, false, "Lịch hẹn này không còn ở trạng thái có thể gửi tiếp.")
	ValidationFeatureConfig           = register("VALIDATION_FEATURE_CONFIG", 400, false, "Cấu hình plugin không hợp lệ. Kiểm tra lại giá trị vừa nhập.")
	ConfigConflict                    = register("CONFIG_CONFLICT", 409, false, "Cấu hình đã thay đổi ở phiên khác. Tải lại plugin rồi thử lại.")
	AIUnavailable                     = register("AI_UNAVAILABLE", 503, true, "AI tạm thời không phản hồi. Thử lại sau hoặc kiểm tra Nhà cung cấp AI.")
	AssistNotConfigured               = register("ASSIST_NOT_CONFIGURED", 409, false, "Chưa cấu hình API dịch vụ. Vào Nhà cung cấp AI → API dịch vụ để nhập API.")
	AssistInputInvalid                = register("ASSIST_INPUT_INVALID", 400, false, "Thiếu nội dung hoặc yêu cầu cho API dịch vụ. Giữ nguyên tin nhắn của bạn, nhập lại rồi thử lại.")
	AssistCallFailed                  = register("ASSIST_CALL_FAILED", 502, true, "API dịch vụ không trả lời được. Kiểm tra kết nối API trong Nhà cung cấp AI rồi thử lại.")
	TranslateNotConfigured            = register("TRANSLATE_NOT_CONFIGURED", 409, false, "Chưa bật plugin Dịch tin nhắn hoặc chưa chọn ngôn ngữ đích.")
	TranslateEmpty                    = register("TRANSLATE_EMPTY", 400, false, "Tin nhắn không có nội dung để dịch.")
	TranslateNotAvailable             = register("TRANSLATE_NOT_AVAILABLE", 400, false, "Tin nhắn chưa có bản dịch để hiện hoặc ẩn.")
	InsufficientTokens                = register("INSUFFICIENT_TOKENS", 402, false, "Tài khoản đã hết token AI. Nạp thêm token để bot trả lời tiếp.")
	AISuiteRequired                   = register("AI_SUITE_REQUIRED", 403, false, "Bot chưa mở AI nâng cao. Nâng cấp gói hoặc bật AI suite cho bot này.")
	AISuiteLimit                      = register("AI_SUITE_LIMIT", 409, false, "Gói hiện tại đã dùng hết số bot AI nâng cao. Tắt bớt bot khác hoặc nâng cấp gói.")
	AILanesLimit                      = register("AI_LANES_LIMIT", 403, false, "Gói hiện tại chỉ mở số luồng AI thấp hơn. Nâng cấp gói để tăng số luồng.")
	LicenseInvalid                    = register("LICENSE_INVALID", 400, false, "Thông tin gói hoặc thời hạn không hợp lệ.")
	PricingInvalid                    = register("PRICING_INVALID", 400, false, "Bảng giá không hợp lệ. Kiểm tra lại giá từng dịch vụ rồi lưu lại.")
	TokenGrantInvalid                 = register("TOKEN_GRANT_INVALID", 400, false, "Số token cấp phải là số nguyên dương.")
	PaymentRequestPending             = register("PAYMENT_REQUEST_PENDING", 409, false, "Bạn đã có một yêu cầu thanh toán đang chờ duyệt. Vui lòng đợi quản trị viên xử lý xong.")
	PaymentRequestNotFound            = register("PAYMENT_REQUEST_NOT_FOUND", 404, false, "Không tìm thấy yêu cầu thanh toán này hoặc yêu cầu đã được xử lý.")
	AccessExpired                     = register("ACCESS_EXPIRED", 403, false, "Quyền dùng bot này đã hết hạn. Liên hệ quản trị viên để gia hạn.")
	APINotAvailable                   = register("API_NOT_AVAILABLE", 403, false, "Gói hiện tại chưa hỗ trợ API key. Nâng cấp gói để dùng API.")
	APIKeyLimit                       = register("API_KEY_LIMIT", 409, false, "Đã dùng hết số API key của gói hiện tại.")
	APIKeyInvalid                     = register("API_KEY_INVALID", 401, false, "API key không hợp lệ hoặc đã bị thu hồi.")
	APIRateLimited                    = register("API_RATE_LIMITED", 429, true, "Bạn gọi API quá nhanh. Thử lại sau.")
	ActionBlocked                     = register("ACTION_BLOCKED", 429, true, "Thao tác bị chặn 15 phút do gửi yêu cầu liên tục (auto click/macro). Chờ hết thời gian chặn hoặc liên hệ quản trị viên.")
	ClickAbuse                        = register("CLICK_ABUSE", 429, true, "Bạn đang bấm quá nhanh. Đây là cảnh cáo; tiếp tục bấm liên tục sẽ bị chặn tài khoản.")
	UserBlocked                       = register("USER_BLOCKED", 403, false, "Tài khoản đã bị chặn do vi phạm quy tắc sử dụng. Liên hệ quản trị viên để được mở chặn.")
	StorageUnavailable                = register("STORAGE_UNAVAILABLE", 503, true, "Không ghi được database. Yêu cầu chưa hoàn tất, thử lại sau.")
	WorkerUnavailable                 = register("WORKER_UNAVAILABLE", 503, true, "Worker không phản hồi. Bot chưa sẵn sàng, thử lại sau.")
	SendInterrupted                   = register("SEND_INTERRUPTED", 0, true, "Tin bị gián đoạn khi Control Plane khởi động lại nên được đánh dấu gửi lỗi.")
	InternalError                     = register("INTERNAL_ERROR", 500, true, "Lỗi không xác định.")
)
