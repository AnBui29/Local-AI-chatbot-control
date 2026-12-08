const state = {
  conversations: [],
  selected: null,
  filter: "all",
  timer: null,
  eventSource: null,
  reconnectTimer: null,
  polling: false,
  conversationSignature: "",
  messageSignature: "",
  messageThreadKey: "",
  authenticated: false,
  aiGlobalEnabled: false,
  contextMessage: null,
  selectedContacts: new Set(),
  currentUser: null,
  authenticatedGateway: false,
};

const $ = (selector) => document.querySelector(selector);
const contactList = $("#contactList");
const messageList = $("#messageList");
const messageInput = $("#messageInput");
const sendButton = $("#sendButton");
const imageInput = $("#imageInput");
const attachImageButton = $("#attachImageButton");
const imageDraft = $("#imageDraft");
const imageDraftPreview = $("#imageDraftPreview");
const imageDraftName = $("#imageDraftName");
const clearImageButton = $("#clearImageButton");
const refreshButton = $("#refreshButton");
const mediaViewer = $("#mediaViewer");
const viewerScroll = $("#viewerScroll");
const viewerImage = $("#mediaViewerImage");
const viewerFitButton = $("#viewerFitButton");
const viewerActualButton = $("#viewerActualButton");
const toast = $("#toast");
const globalAiToggle = $("#globalAiToggle");
const contactAiToggle = $("#contactAiToggle");
const contactAiControl = $("#contactAiControl");
const hardBlockToggle = $("#hardBlockToggle");
const messageContextMenu = $("#messageContextMenu");
const recallMessageButton = $("#recallMessageButton");
const selectAllContacts = $("#selectAllContacts");
const selectedContactCount = $("#selectedContactCount");
const clearContactSelection = $("#clearContactSelection");
const bulkAiAction = $("#bulkAiAction");
const executeBulkAi = $("#executeBulkAi");
const accountActions = $("#accountActions");
const logoutButton = $("#logoutButton");
const changePasswordButton = $("#changePasswordButton");
const manageUsersButton = $("#manageUsersButton");
const passwordDialog = $("#passwordDialog");
const passwordForm = $("#passwordForm");
const usersDialog = $("#usersDialog");
const userForm = $("#userForm");
const usersList = $("#usersList");
const adminPasswordDialog = $("#adminPasswordDialog");
const adminPasswordForm = $("#adminPasswordForm");
const nightModeToggle = $("#nightModeToggle");
const appShell = $("#appShell");
const conversationLoading = $("#conversationLoading");
const qrPanel = $("#qrPanel");
const qrImage = $("#qrImage");
let toastTimer = null;
const MAX_OUTGOING_IMAGE_BYTES = 10 * 1024 * 1024;
const MAX_OUTGOING_FILE_BYTES = 10 * 1024 * 1024;
const MAX_OUTGOING_MESSAGE_CHARS = 4000;
const OUTGOING_IMAGE_TYPES = new Set(["image/jpeg", "image/png", "image/gif", "image/webp"]);
const OUTGOING_FILE_TYPES = new Map([
  ["pdf", "application/pdf"], ["doc", "application/msword"],
  ["docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"],
  ["xls", "application/vnd.ms-excel"],
  ["xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"],
  ["ppt", "application/vnd.ms-powerpoint"],
  ["pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation"],
  ["txt", "text/plain"], ["csv", "text/csv"],
]);
let draftImageFile = null;
let draftImageUrl = "";

function isViewerAccount() {
  return Boolean(state.currentUser?.isViewer);
}

function accountRole(user) {
  return user?.isAdmin ? "admin" : user?.isViewer ? "viewer" : "staff";
}

function accountRoleLabel(user) {
  return user?.isAdmin ? "Quản trị viên" : user?.isViewer ? "Tài khoản xem" : "Nhân viên";
}

async function accountApi(path, options = {}) {
  const response = await fetch(path, {
    ...options,
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      ...(options.headers || {}),
    },
  });
  const data = await response.json().catch(() => ({}));
  if (response.status === 401) {
    location.replace("/login");
    throw new Error("Phiên đăng nhập đã hết hạn");
  }
  if (!response.ok) throw new Error(data.message || "Không thực hiện được yêu cầu");
  return data;
}

function escapeHtml(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function initials(name) {
  const parts = String(name || "?").trim().split(/\s+/).filter(Boolean);
  return (parts.slice(-2).map((part) => part[0]).join("") || "?").toUpperCase();
}

function avatarMarkup(person, className = "avatar") {
  const name = person?.name || person?.displayName || "?";
  const fallback = escapeHtml(initials(name));
  const image = person?.avatar
    ? `<img src="${escapeHtml(person.avatar)}" alt="" loading="lazy" />`
    : `<span>${fallback}</span>`;
  return `<span class="${className}" data-initials="${fallback}">${image}</span>`;
}

function installAvatarFallbacks(root = document) {
  root.querySelectorAll(".avatar img").forEach((image) => {
    image.addEventListener("error", () => {
      const avatar = image.closest(".avatar");
      if (avatar) avatar.textContent = avatar.dataset.initials || "?";
    }, { once: true });
  });
}

function setAvatar(element, person) {
  if (!element) return;
  const name = person?.name || person?.displayName || "?";
  element.dataset.initials = initials(name);
  element.innerHTML = person?.avatar
    ? `<img src="${escapeHtml(person.avatar)}" alt="" />`
    : `<span>${escapeHtml(initials(name))}</span>`;
  installAvatarFallbacks(element);
}

function toDate(timestamp) {
  const numeric = Number(timestamp);
  return new Date(numeric > 0 && numeric < 10_000_000_000 ? numeric * 1000 : numeric);
}

function formatListTime(timestamp) {
  const date = toDate(timestamp);
  if (Number.isNaN(date.getTime())) return "";
  const now = new Date();
  if (date.toDateString() === now.toDateString()) {
    return date.toLocaleTimeString("vi-VN", { hour: "2-digit", minute: "2-digit" });
  }
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (date.toDateString() === yesterday.toDateString()) return "Hôm qua";
  return date.toLocaleDateString("vi-VN", { day: "2-digit", month: "2-digit" });
}

function formatMessageTime(timestamp) {
  const date = toDate(timestamp);
  return Number.isNaN(date.getTime())
    ? ""
    : date.toLocaleTimeString("vi-VN", { hour: "2-digit", minute: "2-digit" });
}

function friendlyPreview(value) {
  return String(value || "")
    .replace(/^\[Image\]/i, "Ảnh")
    .replace(/^\[Video\]/i, "Video")
    .replace(/^\[Audio\]/i, "Âm thanh")
    .replace(/^\[Attachment\]/i, "Tệp đính kèm");
}

function showToast(message, isError = false) {
  window.clearTimeout(toastTimer);
  toast.textContent = message;
  toast.classList.toggle("error", isError);
  toast.classList.remove("hidden");
  toastTimer = window.setTimeout(() => toast.classList.add("hidden"), 3500);
}

function conversationKey(conversation) {
  return conversation ? `${conversation.type}:${conversation.threadId}` : "";
}

function visibleConversations() {
  const query = $("#searchInput").value.trim().toLocaleLowerCase("vi");
  return state.conversations.filter((conversation) => {
    if (state.filter !== "all" && conversation.type !== state.filter) return false;
    const haystack = `${conversation.name || ""} ${conversation.username || ""} ${conversation.lastMessage || ""}`
      .toLocaleLowerCase("vi");
    return !query || haystack.includes(query);
  });
}

function updateBulkSelectionControls() {
  const visibleKeys = visibleConversations().map(conversationKey);
  const selectedVisible = visibleKeys.filter((key) => state.selectedContacts.has(key));
  const selectedCount = state.selectedContacts.size;
  const loading = executeBulkAi.classList.contains("is-loading");
  selectAllContacts.disabled = visibleKeys.length === 0 || loading;
  selectAllContacts.checked = visibleKeys.length > 0 && selectedVisible.length === visibleKeys.length;
  selectAllContacts.indeterminate = selectedVisible.length > 0 && selectedVisible.length < visibleKeys.length;
  selectedContactCount.textContent = `${selectedCount} đã chọn`;
  clearContactSelection.disabled = selectedCount === 0 || loading;
  bulkAiAction.disabled = loading;
  executeBulkAi.disabled = selectedCount === 0 || !bulkAiAction.value || loading;
}

function renderConversations() {
  const previousScrollTop = contactList.scrollTop;
  const conversations = visibleConversations();
  $("#conversationCount").textContent = String(conversations.length);

  if (!conversations.length) {
    contactList.innerHTML = '<div class="conversation-empty">Không tìm thấy hội thoại.</div>';
    updateBulkSelectionControls();
    return;
  }

  const selectedKey = conversationKey(state.selected);
  contactList.innerHTML = conversations.map((conversation) => {
    const key = conversationKey(conversation);
    const preview = friendlyPreview(conversation.lastMessage)
      || conversation.username
      || (conversation.type === "group" ? "Nhóm Zalo" : "Liên hệ Zalo");
    const hardBlocked = Boolean(conversation.ai?.hardBlocked);
    const effectiveEnabled = conversation.ai
      ? Boolean(conversation.ai.effectiveEnabled)
      : state.aiGlobalEnabled;
    const aiLabel = hardBlocked ? "Đã chặn AI" : (effectiveEnabled ? "AI đang bật" : "AI đang tắt");
    const aiTone = hardBlocked ? "blocked" : (effectiveEnabled ? "on" : "off");
    const checked = state.selectedContacts.has(key);
    return `
      <div class="conversation-row ${checked ? "selected-for-bulk" : ""}">
        <label class="conversation-select" title="Chọn hội thoại này">
          <input type="checkbox" data-contact-select="${escapeHtml(key)}" ${checked ? "checked" : ""} />
          <span class="visually-hidden">Chọn ${escapeHtml(conversation.name || "hội thoại")}</span>
        </label>
        <button class="conversation-item ${key === selectedKey ? "active" : ""}"
          type="button"
          data-thread-id="${escapeHtml(conversation.threadId)}"
          data-type="${escapeHtml(conversation.type)}">
          ${avatarMarkup(conversation, "avatar avatar-small")}
          <span class="conversation-copy">
            <span class="conversation-name">${escapeHtml(conversation.name || "Không tên")}</span>
            <span class="conversation-preview">${escapeHtml(preview)}</span>
          </span>
          <span class="conversation-meta">
            <time>${conversation.lastTs ? formatListTime(conversation.lastTs) : ""}</time>
            <span class="conversation-ai-state ${aiTone}">${aiLabel}</span>
          </span>
        </button>
      </div>`;
  }).join("");

  installAvatarFallbacks(contactList);
  contactList.scrollTop = previousScrollTop;
  updateBulkSelectionControls();
}

function mediaCaption(message) {
  const title = message.media?.title?.trim();
  if (title) return title;
  const content = friendlyPreview(message.content).trim();
  return /^(Ảnh|Video|Âm thanh|Tệp đính kèm)$/i.test(content) ? "" : content;
}

function renderMedia(message) {
  const media = message.media;
  if (!media?.url) return "";
  const url = escapeHtml(media.url);
  const thumb = escapeHtml(media.thumb || media.url);
  const title = mediaCaption(message);
  const caption = title ? `<div class="media-caption">${escapeHtml(title)}</div>` : "";

  if (media.type === "image") {
    return `
      <button class="media-preview-button" type="button" data-media-src="${url}" data-media-alt="${escapeHtml(title || "Ảnh Zalo")}" title="Xem ảnh">
        <img class="message-image" src="${thumb}" alt="${escapeHtml(title || "Ảnh Zalo")}" loading="lazy" />
      </button>
      ${caption}`;
  }
  if (media.type === "video") {
    return `<video class="message-video" controls preload="metadata" src="${url}"></video>${caption}`;
  }
  if (media.type === "audio") {
    return `<audio class="message-audio" controls preload="metadata" src="${url}"></audio>${caption}`;
  }
  return `<a class="attachment-link" href="${url}" target="_blank" rel="noreferrer">Tải tệp đính kèm</a>${caption}`;
}

function renderMessages(messages, forceBottom = false) {
  const previousTop = messageList.scrollTop;
  const previousHeight = messageList.scrollHeight;
  const distanceFromBottom = previousHeight - previousTop - messageList.clientHeight;
  const wasNearBottom = distanceFromBottom < 90;

  if (!messages.length) {
    messageList.innerHTML = `
      <div class="empty-state">
        <strong>Chưa có tin nhắn trong phiên này</strong>
        <span>Tin nhắn mới sẽ xuất hiện khi bộ lắng nghe Zalo đang kết nối.</span>
      </div>`;
    return;
  }

  messageList.innerHTML = messages.map((message) => {
    const author = message.isSelf ? "Bạn" : (message.senderName || state.selected?.name || "Liên hệ");
    const body = message.media
      ? renderMedia(message)
      : `<div class="message-text">${escapeHtml(message.content || "")}</div>`;
    return `
      <article class="message-row ${message.isSelf ? "self" : ""} ${message.recalled ? "recalled" : ""}"
        data-message-id="${escapeHtml(message.id || "")}"
        data-msg-id="${escapeHtml(message.msgId || "")}"
        data-cli-msg-id="${escapeHtml(message.cliMsgId || "")}"
        data-can-recall="${message.canRecall ? "true" : "false"}"
        title="${message.canRecall ? "Nhấn chuột phải để thu hồi" : ""}">
        <div class="message-bubble">
          <div class="message-author">${escapeHtml(author)}</div>
          ${body}
          <div class="message-meta">${formatMessageTime(message.ts)}${message.isSelf ? " · Đã gửi" : ""}</div>
        </div>
      </article>`;
  }).join("");

  messageList.querySelectorAll(".message-image").forEach((image) => {
    image.addEventListener("error", () => {
      image.alt = "Không tải được ảnh";
      image.closest(".media-preview-button")?.classList.add("media-error");
    }, { once: true });
  });

  if (forceBottom || wasNearBottom) {
    messageList.scrollTop = messageList.scrollHeight;
  } else {
    const heightDelta = messageList.scrollHeight - previousHeight;
    messageList.scrollTop = Math.max(0, previousTop + heightDelta);
  }
}

async function loadMessages(forceBottom = false) {
  if (!state.selected) return;
  const selectedKey = conversationKey(state.selected);
  const response = await fetch(`/api/messages?threadId=${encodeURIComponent(state.selected.threadId)}&type=${encodeURIComponent(state.selected.type)}`);
  if (!response.ok) throw new Error("Không tải được tin nhắn");
  const data = await response.json();
  if (selectedKey !== conversationKey(state.selected)) return;

  const messages = data.messages || [];
  const signature = JSON.stringify(messages.map((message) => [
    message.id,
    message.ts,
    message.content,
    message.media?.type || "",
    message.media?.url || "",
    message.media?.thumb || "",
  ]));
  if (!forceBottom && state.messageThreadKey === selectedKey && state.messageSignature === signature) return;

  state.messageThreadKey = selectedKey;
  state.messageSignature = signature;
  renderMessages(messages, forceBottom);
}

function updateChatHeader(conversation) {
  $("#chatName").textContent = conversation.name || "Không tên";
  $("#chatHandle").textContent = conversation.type === "group"
    ? "Hội thoại nhóm"
    : (conversation.username ? `@${conversation.username}` : "Hội thoại cá nhân");
  setAvatar($("#chatAvatar"), conversation);
  messageInput.placeholder = `Nhắn tin tới ${conversation.name || "hội thoại"}`;
}

async function selectConversation(conversation) {
  if (!conversation) return;
  const nextKey = conversationKey(conversation);
  const changed = nextKey !== conversationKey(state.selected);
  state.selected = conversation;
  if (changed) clearDraftImage();
  appShell.classList.add("chat-open");
  if (changed) {
    state.messageThreadKey = "";
    state.messageSignature = "";
    messageList.innerHTML = isViewerAccount()
      ? '<div class="empty-state"><strong>Tài khoản xem</strong><span>Bạn có thể quản lý AI nhưng không được mở nội dung chat.</span></div>'
      : '<div class="empty-state"><span class="loading-spinner" aria-hidden="true"></span><strong>Đang tải tin nhắn...</strong></div>';
  }

  updateChatHeader(conversation);
  messageInput.disabled = isViewerAccount();
  sendButton.disabled = isViewerAccount();
  attachImageButton.disabled = isViewerAccount();
  renderConversations();
  conversationLoading.hidden = false;

  try {
    await Promise.all([
      isViewerAccount() ? Promise.resolve() : loadMessages(changed),
      loadAiStatus(),
    ]);
  } catch (error) {
    showToast(error.message, true);
  } finally {
    conversationLoading.hidden = true;
  }
}

async function loadConversations() {
  const response = await fetch("/api/conversations");
  if (!response.ok) throw new Error("Không tải được danh sách hội thoại");
  const data = await response.json();
  const conversations = data.conversations || [];
  const signature = JSON.stringify(conversations.map((conversation) => [
    conversation.type,
    conversation.threadId,
    conversation.name,
    conversation.username,
    conversation.avatar,
    conversation.lastMessage,
    conversation.lastTs,
    conversation.ai?.enabled,
    conversation.ai?.effectiveEnabled,
    conversation.ai?.hardBlocked,
  ]));

  state.conversations = conversations;
  const availableKeys = new Set(conversations.map(conversationKey));
  for (const key of state.selectedContacts) {
    if (!availableKeys.has(key)) state.selectedContacts.delete(key);
  }
  if (state.selected) {
    const freshSelected = conversations.find((item) => conversationKey(item) === conversationKey(state.selected));
    if (freshSelected) {
      state.selected = freshSelected;
      updateChatHeader(freshSelected);
    }
  }

  if (state.conversationSignature !== signature) {
    state.conversationSignature = signature;
    renderConversations();
  }

}

async function loadCurrentUser() {
  const response = await fetch("/auth/me", { credentials: "same-origin" });
  if (response.status === 404) {
    // Direct localhost access is intentionally kept for the owner/debugger.
    state.authenticatedGateway = false;
    state.currentUser = null;
    accountActions.hidden = true;
    return;
  }
  if (response.status === 401) {
    location.replace("/login");
    throw new Error("Bạn chưa đăng nhập");
  }
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.message || "Không kiểm tra được phiên đăng nhập");
  state.authenticatedGateway = true;
  state.currentUser = data;
  accountActions.hidden = false;
  manageUsersButton.hidden = !data.isAdmin;
  document.body.classList.toggle("viewer-mode", isViewerAccount());
  accountActions.title = `${data.displayName || data.username} · ${data.isAdmin ? "Quản trị" : (data.isViewer ? "Tài khoản xem" : "Nhân viên")}`;
  $("#accountName").textContent = data.displayName || data.username;
  $("#accountHandle").textContent = `@${data.username} · ${accountRoleLabel(data)}`;
  setAvatar($("#accountAvatar"), data);
}

async function logout() {
  logoutButton.disabled = true;
  try {
    await fetch("/auth/logout", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: "{}",
    });
  } finally {
    location.replace("/login");
  }
}

function openPasswordDialog() {
  passwordForm.reset();
  $("#passwordError").textContent = "";
  passwordDialog.showModal();
  $("#currentPassword").focus();
}

async function changeOwnPassword(event) {
  event.preventDefault();
  const button = $("#savePasswordButton");
  const errorBox = $("#passwordError");
  button.disabled = true;
  button.textContent = "Đang lưu...";
  errorBox.textContent = "";
  try {
    const response = await fetch("/auth/password", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        currentPassword: $("#currentPassword").value,
        newPassword: $("#newPassword").value,
      }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.message || "Không đổi được mật khẩu");
    passwordDialog.close();
    showToast("Đã đổi mật khẩu");
  } catch (error) {
    errorBox.textContent = error.message;
  } finally {
    button.disabled = false;
    button.textContent = "Lưu mật khẩu";
  }
}

function renderUsers(users) {
  if (!users.length) {
    usersList.innerHTML = '<div class="users-loading">Chưa có tài khoản</div>';
    return;
  }
  usersList.innerHTML = users.map((user) => {
    const ownAccount = user.username === state.currentUser?.username;
    return `
      <div class="user-row">
        <div class="user-copy">
          <strong>${escapeHtml(user.displayName)}</strong>
          <span>@${escapeHtml(user.username)} · ${accountRoleLabel(user)} · ${user.enabled ? "Đang hoạt động" : "Đã khóa"}</span>
        </div>
        <div class="user-actions">
          <button type="button" data-user-action="password" data-username="${escapeHtml(user.username)}">Đổi mật khẩu</button>
          <button type="button" data-user-action="status" data-enabled="${user.enabled ? "false" : "true"}" data-username="${escapeHtml(user.username)}"${ownAccount ? " disabled" : ""}>${user.enabled ? "Khóa" : "Mở khóa"}</button>
          <select data-user-role data-username="${escapeHtml(user.username)}" aria-label="Loại tài khoản của ${escapeHtml(user.username)}"${ownAccount ? " disabled" : ""}>
            <option value="staff" ${accountRole(user) === "staff" ? "selected" : ""}>Nhân viên</option>
            <option value="viewer" ${accountRole(user) === "viewer" ? "selected" : ""}>Tài khoản xem</option>
            <option value="admin" ${accountRole(user) === "admin" ? "selected" : ""}>Quản trị viên</option>
          </select>
          <button class="danger-button" type="button" data-user-action="delete" data-username="${escapeHtml(user.username)}"${ownAccount ? " disabled" : ""}>Xóa</button>
        </div>
      </div>`;
  }).join("");
}

async function loadUsers() {
  usersList.innerHTML = '<div class="users-loading">Đang tải tài khoản...</div>';
  try {
    renderUsers(await accountApi("/admin/users"));
  } catch (error) {
    usersList.innerHTML = `<div class="users-loading">${escapeHtml(error.message)}</div>`;
  }
}

async function openUsersDialog() {
  $("#usersError").textContent = "";
  if (!usersDialog.open) usersDialog.showModal();
  await loadUsers();
}

async function createUser(event) {
  event.preventDefault();
  const button = event.submitter;
  $("#usersError").textContent = "";
  if (button) button.disabled = true;
  try {
    await accountApi("/admin/users", {
      method: "POST",
      body: JSON.stringify({
        username: $("#newUsername").value.trim(),
        displayName: $("#newDisplayName").value.trim(),
        password: $("#newUserPassword").value,
        role: $("#newUserRole").value,
      }),
    });
    userForm.reset();
    await loadUsers();
    showToast("Đã tạo tài khoản");
  } catch (error) {
    $("#usersError").textContent = error.message;
  } finally {
    if (button) button.disabled = false;
  }
}

async function handleUserAction(event) {
  const button = event.target.closest("[data-user-action]");
  if (!button) return;
  const username = button.dataset.username;
  const action = button.dataset.userAction;
  if (action === "password") {
    $("#adminPasswordUsername").value = username;
    $("#adminPasswordAccount").textContent = `Tài khoản: ${username}`;
    $("#adminNewPassword").value = "";
    $("#adminPasswordError").textContent = "";
    usersDialog.close();
    adminPasswordDialog.showModal();
    $("#adminNewPassword").focus();
    return;
  }
  if (action === "delete" && !window.confirm(`Xóa tài khoản ${username}? Tài khoản này sẽ bị đăng xuất ngay.`)) return;
  button.disabled = true;
  try {
    const path = action === "delete" ? "/admin/users/delete" : "/admin/users/status";
    const body = action === "delete"
      ? { username }
      : { username, enabled: button.dataset.enabled === "true" };
    await accountApi(path, { method: "POST", body: JSON.stringify(body) });
    showToast(action === "delete" ? "Đã xóa tài khoản" : "Đã cập nhật trạng thái tài khoản");
    await loadUsers();
  } catch (error) {
    showToast(error.message, true);
    button.disabled = false;
  }
}

async function changeUserRole(event) {
  const selector = event.target.closest("[data-user-role]");
  if (!selector) return;
  selector.disabled = true;
  try {
    await accountApi("/admin/users/role", {
      method: "POST",
      body: JSON.stringify({ username: selector.dataset.username, role: selector.value }),
    });
    showToast("Đã cập nhật loại tài khoản");
  } catch (error) {
    showToast(error.message, true);
  } finally {
    await loadUsers();
  }
}

async function changeManagedPassword(event) {
  event.preventDefault();
  const button = event.submitter;
  $("#adminPasswordError").textContent = "";
  if (button) button.disabled = true;
  try {
    await accountApi("/admin/users/password", {
      method: "POST",
      body: JSON.stringify({
        username: $("#adminPasswordUsername").value,
        password: $("#adminNewPassword").value,
      }),
    });
    adminPasswordDialog.close();
    await openUsersDialog();
    showToast("Đã đặt mật khẩu mới");
  } catch (error) {
    $("#adminPasswordError").textContent = error.message;
  } finally {
    if (button) button.disabled = false;
  }
}

async function loadStatus() {
  const response = await fetch("/api/status");
  if (!response.ok) throw new Error("Không kết nối được máy chủ Zalo");
  const data = await response.json();
  state.authenticated = Boolean(data.authenticated);
  appShell.classList.toggle("show-login", !state.authenticated);
  if (!state.authenticated) {
    $("#chatName").textContent = "Đăng nhập ZaloJS";
    $("#chatHandle").textContent = "Quét QR bằng ứng dụng Zalo trên điện thoại";
  } else if (!state.selected) {
    $("#chatName").textContent = "Chọn một cuộc trò chuyện";
    $("#chatHandle").textContent = "Tin nhắn được đồng bộ trực tiếp từ ZaloJS";
  }
  const profile = data.profile || {};
  const accountProfile = state.currentUser || profile;
  $("#accountName").textContent = accountProfile.displayName || "Tài khoản Zalo";
  $("#accountHandle").textContent = state.currentUser
    ? `@${state.currentUser.username} · ${accountRoleLabel(state.currentUser)}`
    : (profile.username ? `@${profile.username}` : "Đăng nhập cục bộ");
  $("#connectionState").textContent = data.connected
    ? "Đã kết nối · đang nhận tin"
    : data.state === "waiting_qr" ? "Đang chờ quét QR"
      : data.state === "error" ? (data.error || "Đăng nhập Zalo lỗi")
        : "Đang kết nối lại...";
  $("#statusDot").classList.toggle("online", Boolean(data.connected));
  $("#statusDot").classList.toggle("offline", !data.connected);
  $("#listenerBadge").textContent = data.connected ? "ĐANG NHẬN TIN" : "MẤT KẾT NỐI";
  $("#listenerBadge").classList.toggle("offline", !data.connected);
  setAvatar($("#accountAvatar"), accountProfile);
  qrPanel.hidden = Boolean(data.authenticated);
  qrImage.hidden = !data.qrAvailable;
  if (!data.authenticated && data.qrAvailable && !qrImage.dataset.ready) {
    qrImage.src = `/qr.png?v=${Date.now()}`;
    qrImage.dataset.ready = "true";
  }
  if (data.authenticated) {
    qrImage.removeAttribute("src");
    qrImage.hidden = true;
    delete qrImage.dataset.ready;
  }
  return data;
}

async function loadAiStatus() {
  const selectedId = state.selected ? conversationKey(state.selected) : "";
  const response = await fetch(`/api/ai/status${selectedId ? `?contactId=${encodeURIComponent(selectedId)}` : ""}`);
  if (!response.ok) throw new Error("Không tải được trạng thái auto chat");
  const data = await response.json();
  state.aiGlobalEnabled = Boolean(data.globalEnabled);
  globalAiToggle.checked = state.aiGlobalEnabled;
  globalAiToggle.disabled = false;
  $("#globalAiState").textContent = state.aiGlobalEnabled ? "Đã bật" : "Đã tắt";
  $("#globalAiState").dataset.tone = state.aiGlobalEnabled ? "on" : "off";
  nightModeToggle.checked = Boolean(data.nightModeEnabled);
  nightModeToggle.disabled = false;
  $("#nightModeState").textContent = nightModeToggle.checked ? "Đã bật" : "Đã tắt";
  $("#nightModeState").dataset.tone = nightModeToggle.checked ? "on" : "off";
  contactAiControl.hidden = !state.selected;
  if (state.selected) {
    contactAiToggle.checked = Boolean(data.contact?.effective_enabled);
    contactAiToggle.disabled = Boolean(data.contact?.hard_blocked);
    hardBlockToggle.checked = Boolean(data.contact?.hard_blocked);
    hardBlockToggle.disabled = false;
    contactAiControl.title = data.contact?.hard_blocked ? "Khách này đang bị chặn AI hoàn toàn" : "Bật hoặc tắt AI riêng cho khách này";
  }
}

async function updateAi(url, payload, toggle, successMessage) {
  const previous = !toggle.checked;
  toggle.disabled = true;
  try {
    const response = await fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || data.message || "Không cập nhật được auto chat");
    showToast(successMessage);
    await loadAiStatus();
  } catch (error) {
    toggle.checked = previous;
    toggle.disabled = false;
    showToast(error.message, true);
  }
}

async function executeBulkAiAction() {
  const ids = [...state.selectedContacts];
  const action = bulkAiAction.value;
  if (!ids.length || !action || executeBulkAi.classList.contains("is-loading")) return;

  const originalLabel = executeBulkAi.textContent;
  executeBulkAi.classList.add("is-loading");
  executeBulkAi.textContent = "Đang thực thi...";
  updateBulkSelectionControls();
  try {
    const response = await fetch("/api/ai/bulk", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ids, action }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || "Không thực thi được thao tác AI");
    const actionLabel = bulkAiAction.selectedOptions[0]?.textContent || "Cập nhật AI";
    const skipped = Number(data.skipped || 0);
    showToast(
      `${actionLabel}: đã áp dụng cho ${data.applied ?? ids.length} hội thoại${skipped ? `, bỏ qua ${skipped} hội thoại đang bị chặn` : ""}.`,
    );
    state.selectedContacts.clear();
    bulkAiAction.value = "";
    await loadConversations();
    if (state.selected) await loadAiStatus();
  } catch (error) {
    showToast(error.message, true);
  } finally {
    executeBulkAi.classList.remove("is-loading");
    executeBulkAi.textContent = originalLabel;
    renderConversations();
  }
}

function resizeComposer() {
  messageInput.style.height = "auto";
  messageInput.style.height = `${Math.min(messageInput.scrollHeight, 132)}px`;
}

function formatImageSize(bytes) {
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${Math.max(1, Math.ceil(bytes / 1024))} KB`;
}

function outgoingImageType(file) {
  const declared = String(file?.type || "").toLowerCase();
  if (OUTGOING_IMAGE_TYPES.has(declared)) return declared;
  const extension = String(file?.name || "").toLowerCase().match(/\.(jpe?g|png|gif|webp)$/)?.[1];
  return ({ jpg: "image/jpeg", jpeg: "image/jpeg", png: "image/png", gif: "image/gif", webp: "image/webp" })[extension] || "";
}

function outgoingFileType(file) {
  const extension = String(file?.name || "").toLowerCase().match(/\.([a-z0-9]+)$/)?.[1] || "";
  return OUTGOING_FILE_TYPES.get(extension) || "";
}

function clearDraftImage() {
  draftImageFile = null;
  imageInput.value = "";
  if (draftImageUrl) URL.revokeObjectURL(draftImageUrl);
  draftImageUrl = "";
  imageDraftPreview.removeAttribute("src");
  imageDraftName.textContent = "";
  imageDraft.classList.remove("file-draft");
  imageDraft.hidden = true;
}

function setDraftImage(candidate) {
  const type = outgoingImageType(candidate);
  const documentType = outgoingFileType(candidate);
  if (!candidate || (!type && !documentType)) {
    showToast("Chỉ hỗ trợ ảnh, PDF, Office, TXT hoặc CSV", true);
    return false;
  }
  const limit = type ? MAX_OUTGOING_IMAGE_BYTES : MAX_OUTGOING_FILE_BYTES;
  if (!candidate.size || candidate.size > limit) {
    showToast(type ? "Ảnh phải nhỏ hơn hoặc bằng 10 MB" : "Tài liệu phải nhỏ hơn hoặc bằng 10 MB", true);
    return false;
  }
  const normalizedType = type || documentType;
  draftImageFile = candidate.type === normalizedType
    ? candidate
    : new File([candidate], candidate.name || `clipboard-${Date.now()}.${normalizedType.split("/")[1]}`, {
      type: normalizedType,
      lastModified: candidate.lastModified || Date.now(),
    });
  if (draftImageUrl) URL.revokeObjectURL(draftImageUrl);
  draftImageUrl = type ? URL.createObjectURL(draftImageFile) : "";
  if (draftImageUrl) imageDraftPreview.src = draftImageUrl;
  else imageDraftPreview.removeAttribute("src");
  imageDraft.classList.toggle("file-draft", Boolean(documentType));
  imageDraftName.textContent = `${draftImageFile.name || "Ảnh clipboard"} · ${formatImageSize(draftImageFile.size)}`;
  imageDraft.hidden = false;
  return true;
}

function clipboardImage(event) {
  const clipboard = event.clipboardData;
  const item = Array.from(clipboard?.items || []).find((entry) => (
    entry.kind === "file" && (entry.type.startsWith("image/") || !entry.type)
  ));
  const itemFile = item?.getAsFile?.();
  if (itemFile && outgoingImageType(itemFile)) return itemFile;
  return Array.from(clipboard?.files || []).find((file) => outgoingImageType(file)) || null;
}

function readImageData(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result || ""));
    reader.onerror = () => reject(new Error("Không đọc được tệp đã chọn"));
    reader.readAsDataURL(file);
  });
}

async function sendMessage(event) {
  event.preventDefault();
  if (!state.selected || sendButton.disabled) return;
  const selected = state.selected;
  const selectedKey = conversationKey(selected);
  const message = messageInput.value.trim();
  const image = draftImageFile;
  if (!message && !image) return;
  if ([...message].length > MAX_OUTGOING_MESSAGE_CHARS) {
    showToast(`Tin nhắn quá dài (tối đa ${MAX_OUTGOING_MESSAGE_CHARS} ký tự)`, true);
    return;
  }

  sendButton.disabled = true;
  sendButton.classList.add("is-loading");
  messageInput.disabled = true;
  attachImageButton.disabled = true;
  try {
    const attachmentData = image ? await readImageData(image) : "";
    const imageData = image && outgoingImageType(image) ? attachmentData : "";
    const fileData = image && !outgoingImageType(image) ? attachmentData : "";
    const response = await fetch("/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        threadId: selected.threadId,
        type: selected.type,
        message,
        imageData,
        fileData,
        filename: image?.name || "",
      }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || "Không gửi được tin nhắn");
    if (selectedKey === conversationKey(state.selected)) {
      messageInput.value = "";
      clearDraftImage();
      resizeComposer();
    }
    showToast("Đã gửi tin nhắn");
    window.setTimeout(() => loadMessages(false).catch(() => {}), 450);
  } catch (error) {
    showToast(error.message, true);
  } finally {
    sendButton.classList.remove("is-loading");
    messageInput.disabled = false;
    sendButton.disabled = false;
    attachImageButton.disabled = isViewerAccount();
    messageInput.focus();
  }
}

function closeMessageContextMenu() {
  state.contextMessage = null;
  messageContextMenu.hidden = true;
  recallMessageButton.disabled = false;
  recallMessageButton.classList.remove("is-loading");
  recallMessageButton.textContent = "Thu hồi tin nhắn";
}

function openMessageContextMenu(event, row) {
  if (!state.selected || row.dataset.canRecall !== "true") return;
  event.preventDefault();
  state.contextMessage = {
    threadId: state.selected.threadId,
    type: state.selected.type,
    msgId: row.dataset.msgId,
    cliMsgId: row.dataset.cliMsgId,
  };
  messageContextMenu.hidden = false;
  const rect = messageContextMenu.getBoundingClientRect();
  const margin = 8;
  messageContextMenu.style.left = `${Math.max(margin, Math.min(event.clientX, window.innerWidth - rect.width - margin))}px`;
  messageContextMenu.style.top = `${Math.max(margin, Math.min(event.clientY, window.innerHeight - rect.height - margin))}px`;
  recallMessageButton.focus();
}

async function recallSelectedMessage() {
  const target = state.contextMessage;
  if (!target || recallMessageButton.disabled) return;
  recallMessageButton.disabled = true;
  recallMessageButton.classList.add("is-loading");
  recallMessageButton.textContent = "Đang thu hồi...";
  try {
    const response = await fetch("/api/recall", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(target),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || "Không thu hồi được tin nhắn");
    closeMessageContextMenu();
    showToast("Đã thu hồi tin nhắn");
    await loadMessages(false);
  } catch (error) {
    recallMessageButton.disabled = false;
    recallMessageButton.classList.remove("is-loading");
    recallMessageButton.textContent = "Thu hồi tin nhắn";
    showToast(error.message, true);
  }
}

function setViewerMode(mode) {
  const actual = mode === "actual";
  viewerScroll.classList.toggle("fit", !actual);
  viewerScroll.classList.toggle("actual", actual);
  viewerImage.classList.toggle("fit", !actual);
  viewerImage.classList.toggle("actual", actual);
  viewerFitButton.classList.toggle("active", !actual);
  viewerActualButton.classList.toggle("active", actual);
  viewerScroll.scrollTop = 0;
  viewerScroll.scrollLeft = 0;
}

function openMediaViewer(source, alt) {
  viewerImage.src = source;
  viewerImage.alt = alt || "Ảnh Zalo";
  setViewerMode("fit");
  mediaViewer.classList.remove("hidden");
  mediaViewer.setAttribute("aria-hidden", "false");
  $("#mediaViewerClose").focus();
}

function closeMediaViewer() {
  mediaViewer.classList.add("hidden");
  mediaViewer.setAttribute("aria-hidden", "true");
  viewerImage.removeAttribute("src");
}

async function refreshAll(showResult = false) {
  if (state.polling) return;
  state.polling = true;
  refreshButton.classList.add("loading");
  try {
    const status = await loadStatus();
    await loadAiStatus();
    if (!status.authenticated) return;
    await loadConversations();
    if (state.selected) await loadMessages(false);
    if (showResult) showToast("Đã làm mới dữ liệu");
  } catch (error) {
    if (showResult) showToast(error.message, true);
  } finally {
    state.polling = false;
    refreshButton.classList.remove("loading");
  }
}

contactList.addEventListener("click", (event) => {
  const button = event.target.closest(".conversation-item");
  if (!button) return;
  const conversation = state.conversations.find((item) => (
    String(item.threadId) === button.dataset.threadId && item.type === button.dataset.type
  ));
  selectConversation(conversation);
});

contactList.addEventListener("change", (event) => {
  const checkbox = event.target.closest("[data-contact-select]");
  if (!checkbox) return;
  const key = checkbox.dataset.contactSelect;
  if (checkbox.checked) state.selectedContacts.add(key);
  else state.selectedContacts.delete(key);
  checkbox.closest(".conversation-row")?.classList.toggle("selected-for-bulk", checkbox.checked);
  updateBulkSelectionControls();
});

selectAllContacts.addEventListener("change", () => {
  for (const conversation of visibleConversations()) {
    const key = conversationKey(conversation);
    if (selectAllContacts.checked) state.selectedContacts.add(key);
    else state.selectedContacts.delete(key);
  }
  renderConversations();
});

clearContactSelection.addEventListener("click", () => {
  state.selectedContacts.clear();
  renderConversations();
});

bulkAiAction.addEventListener("change", updateBulkSelectionControls);
executeBulkAi.addEventListener("click", executeBulkAiAction);
logoutButton.addEventListener("click", logout);
changePasswordButton.addEventListener("click", openPasswordDialog);
manageUsersButton.addEventListener("click", openUsersDialog);
passwordForm.addEventListener("submit", changeOwnPassword);
$("#closePasswordDialog").addEventListener("click", () => passwordDialog.close());
$("#cancelPasswordChange").addEventListener("click", () => passwordDialog.close());
$("#closeUsersDialog").addEventListener("click", () => usersDialog.close());
userForm.addEventListener("submit", createUser);
usersList.addEventListener("click", handleUserAction);
usersList.addEventListener("change", changeUserRole);
$("#closeAdminPasswordDialog").addEventListener("click", () => adminPasswordDialog.close());
adminPasswordForm.addEventListener("submit", changeManagedPassword);

$("#backButton").addEventListener("click", () => {
  appShell.classList.remove("chat-open");
  messageInput.blur();
});

messageList.addEventListener("click", (event) => {
  const preview = event.target.closest(".media-preview-button");
  if (!preview) return;
  openMediaViewer(preview.dataset.mediaSrc, preview.dataset.mediaAlt);
});

messageList.addEventListener("contextmenu", (event) => {
  const row = event.target.closest(".message-row");
  if (row) openMessageContextMenu(event, row);
});

recallMessageButton.addEventListener("click", recallSelectedMessage);
document.addEventListener("pointerdown", (event) => {
  if (!messageContextMenu.hidden && !event.target.closest("#messageContextMenu")) {
    closeMessageContextMenu();
  }
});
messageList.addEventListener("scroll", closeMessageContextMenu, { passive: true });
window.addEventListener("resize", closeMessageContextMenu);

$("#searchInput").addEventListener("input", renderConversations);
document.querySelectorAll(".filter-tab").forEach((button) => {
  button.addEventListener("click", () => {
    state.filter = button.dataset.filter;
    document.querySelectorAll(".filter-tab").forEach((item) => item.classList.toggle("active", item === button));
    renderConversations();
  });
});

refreshButton.addEventListener("click", () => refreshAll(true));
globalAiToggle.addEventListener("change", () => updateAi(
  "/api/ai/global",
  { enabled: globalAiToggle.checked },
  globalAiToggle,
  globalAiToggle.checked ? "Đã bật auto chat cho khách mới" : "Đã tắt auto chat mặc định",
));
nightModeToggle.addEventListener("change", () => updateAi(
  "/api/ai/night-mode",
  { enabled: nightModeToggle.checked },
  nightModeToggle,
  nightModeToggle.checked ? "Đã bật chặn báo giá ban đêm" : "Đã tắt chặn báo giá ban đêm",
));
contactAiToggle.addEventListener("change", () => {
  if (!state.selected) return;
  updateAi(
    "/api/ai/contact",
    { id: conversationKey(state.selected), enabled: contactAiToggle.checked },
    contactAiToggle,
    contactAiToggle.checked ? "Đã bật AI cho khách này" : "Đã tắt AI cho khách này",
  );
});
hardBlockToggle.addEventListener("change", () => {
  if (!state.selected) return;
  updateAi(
    "/api/ai/hard-block",
    { id: conversationKey(state.selected), blocked: hardBlockToggle.checked },
    hardBlockToggle,
    hardBlockToggle.checked ? "Đã chặn AI cho khách này" : "Đã bỏ chặn AI cho khách này",
  );
});
$("#composer").addEventListener("submit", sendMessage);
attachImageButton.addEventListener("click", () => imageInput.click());
imageInput.addEventListener("change", () => {
  const file = imageInput.files?.[0];
  if (file && !setDraftImage(file)) imageInput.value = "";
});
clearImageButton.addEventListener("click", clearDraftImage);
messageInput.addEventListener("input", resizeComposer);
messageInput.addEventListener("paste", (event) => {
  const image = clipboardImage(event);
  if (!image) return;
  event.preventDefault();
  setDraftImage(image);
});
messageInput.addEventListener("keydown", (event) => {
  if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
    event.preventDefault();
    $("#composer").requestSubmit();
  }
});

viewerFitButton.addEventListener("click", () => setViewerMode("fit"));
viewerActualButton.addEventListener("click", () => setViewerMode("actual"));
$("#mediaViewerClose").addEventListener("click", closeMediaViewer);
document.addEventListener("keydown", (event) => {
  if (event.key !== "Escape") return;
  if (!messageContextMenu.hidden) closeMessageContextMenu();
  else if (!mediaViewer.classList.contains("hidden")) closeMediaViewer();
});

document.addEventListener("visibilitychange", () => {
  if (!document.hidden) refreshAll(false);
});

function scheduleEventReconnect() {
  if (state.reconnectTimer) return;
  state.reconnectTimer = window.setTimeout(() => {
    state.reconnectTimer = null;
    connectEventStream();
  }, 5000);
}

function connectEventStream() {
  if (!("EventSource" in window) || state.eventSource || isViewerAccount()) return;
  const source = new EventSource("/api/events");
  state.eventSource = source;
  source.addEventListener("message", async (event) => {
    try {
      const changed = JSON.parse(event.data || "{}");
      await loadConversations();
      if (state.selected
          && String(state.selected.threadId) === String(changed.threadId)
          && state.selected.type === changed.type) {
        await loadMessages(false);
      }
    } catch (error) {
      showToast(error.message, true);
    }
  });
  source.addEventListener("status", () => loadStatus().catch(() => {}));
  source.onerror = () => {
    source.close();
    if (state.eventSource === source) state.eventSource = null;
    scheduleEventReconnect();
  };
}

async function boot() {
  try {
    await loadCurrentUser();
    await refreshAll(false);
  } catch (error) {
    $("#connectionState").textContent = error.message;
    $("#statusDot").classList.add("offline");
    contactList.innerHTML = `<div class="conversation-empty">${escapeHtml(error.message)}</div>`;
  } finally {
    document.body.classList.remove("app-loading");
    connectEventStream();
    state.timer = window.setInterval(() => {
      if (!document.hidden) refreshAll(false);
    }, 15000);
  }
}

boot();
