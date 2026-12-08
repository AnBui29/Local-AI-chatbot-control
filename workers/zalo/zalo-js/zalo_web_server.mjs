import http from "node:http";
import { mkdir, readFile, unlink, writeFile } from "node:fs/promises";
import { existsSync } from "node:fs";
import { randomUUID } from "node:crypto";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { Zalo, LoginQRCallbackEventType, ThreadType } from "zca-js";
import sharp from "sharp";
import { normalizeOutgoingDocument, validDocumentSignature } from "./document_upload.mjs";

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const BOT_ROOT = path.resolve(ROOT, "..");
const PUBLIC_DIR = path.join(ROOT, "public");
const CHAT_MEDIA_DIR = process.env.ZALO_MEDIA_DIR
  ? path.resolve(process.env.ZALO_MEDIA_DIR)
  : path.resolve(BOT_ROOT, "..", "..", "data", "chat_media");
const SESSION_PATH = process.env.ZALO_SESSION_PATH
  ? path.resolve(process.env.ZALO_SESSION_PATH)
  : path.join(ROOT, "zalo_session.json");
const QR_PATH = process.env.ZALO_QR_PATH
  ? path.resolve(process.env.ZALO_QR_PATH)
  : path.join(ROOT, "qr.png");
const HOST = "127.0.0.1";
const PORT = Number(process.env.ZALO_JS_PORT || process.env.ZALO_SEND_PORT || 5001);
const PYTHON_API = String(
  process.env.ZALO_PYTHON_API || `http://127.0.0.1:${process.env.BOT_API_PORT || 5002}`,
).replace(/\/$/, "");
const INTERNAL_SECRET = String(process.env.ZALO_JS_SECRET || "");
const CONTROL_PLANE_FORWARD = String(process.env.ZALO_CONTROL_PLANE_URL || "").replace(/\/$/, "");
const INSTANCE_ID = String(process.env.ZALO_INSTANCE_ID || "");
const MAX_MESSAGES_PER_THREAD = 200;
const MAX_OUTGOING_IMAGE_BYTES = 10 * 1024 * 1024;
const MAX_OUTGOING_FILE_BYTES = 10 * 1024 * 1024;
const MAX_OUTGOING_MESSAGE_CHARS = 4000;
const MAX_JSON_BODY_BYTES = 16 * 1024 * 1024;

function isLocalBrowserRequest(request) {
  const hostHeader = String(request.headers.host || "").toLowerCase();
  const hostname = hostHeader.startsWith("[")
    ? hostHeader.slice(1, hostHeader.indexOf("]"))
    : hostHeader.split(":")[0];
  if (!["127.0.0.1", "localhost", "::1"].includes(hostname)) return false;
  const origin = String(request.headers.origin || "").trim().toLowerCase();
  if (!origin) return true;
  return origin === `http://127.0.0.1:${PORT}`
    || origin === `http://localhost:${PORT}`
    || origin === `http://[::1]:${PORT}`;
}
const OUTGOING_FILE_TYPES = new Map([
  ["pdf", ["application/pdf"]],
  ["doc", ["application/msword", "application/octet-stream"]],
  ["docx", ["application/vnd.openxmlformats-officedocument.wordprocessingml.document", "application/octet-stream"]],
  ["xls", ["application/vnd.ms-excel", "application/octet-stream"]],
  ["xlsx", ["application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "application/octet-stream"]],
  ["ppt", ["application/vnd.ms-powerpoint", "application/octet-stream"]],
  ["pptx", ["application/vnd.openxmlformats-officedocument.presentationml.presentation", "application/octet-stream"]],
  ["txt", ["text/plain", "application/octet-stream"]],
  ["csv", ["text/csv", "text/plain", "application/vnd.ms-excel", "application/octet-stream"]],
]);

let api;
let profile;
let listenerConnected = false;
let webServer;
let shuttingDown = false;
let authState = "starting";
let authError = "";
let qrAvailable = existsSync(QR_PATH);
let qrRetryAction = null;
let qrRetryPending = false;
const friendCache = { value: [], loadedAt: 0 };
const groupCache = new Map();
const messageStore = new Map();
const forwardedMessageIds = new Set();
const forwardedMessageOrder = [];
const groupNoticeAt = new Map();
const eventStreams = new Set();

async function imageMetadataGetter(filePath) {
  const data = await readFile(filePath);
  const metadata = await sharp(data).metadata();
  if (!metadata.width || !metadata.height) {
    throw new Error(`Khong doc duoc kich thuoc anh: ${filePath}`);
  }
  return {
    width: metadata.width,
    height: metadata.height,
    size: data.length,
  };
}

function createZaloClient() {
  return new Zalo({
    logging: false,
    selfListen: true,
    imageMetadataGetter,
  });
}

function publishEvent(type, data = {}) {
  const payload = `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`;
  for (const response of [...eventStreams]) {
    try {
      response.write(payload);
    } catch {
      eventStreams.delete(response);
    }
  }
}

function openEventStream(request, response) {
  response.writeHead(200, {
    "Content-Type": "text/event-stream; charset=utf-8",
    "Cache-Control": "no-cache, no-transform",
    Connection: "keep-alive",
    "X-Accel-Buffering": "no",
  });
  response.write(`event: ready\ndata: ${JSON.stringify({ connected: listenerConnected })}\n\n`);
  eventStreams.add(response);
  const keepAlive = setInterval(() => {
    if (!response.writableEnded) response.write(": keep-alive\n\n");
  }, 20_000);
  request.on("close", () => {
    clearInterval(keepAlive);
    eventStreams.delete(response);
  });
}

async function requestJson(url, options = {}) {
  const response = await fetch(url, {
    ...options,
    headers: {
      "Content-Type": "application/json",
      ...(options.headers || {}),
    },
    signal: AbortSignal.timeout(Number(options.timeout || 120_000)),
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || data.message || `HTTP ${response.status}`);
  return data;
}

// Avatar of a thread is not part of the message payload, so look it up in the
// friend/group caches and fall back to Zalo's user info for strangers.
const userAvatarCache = new Map();

async function resolveUserAvatar(userId) {
  const id = String(userId || "");
  if (!id) return "";
  const cached = userAvatarCache.get(id);
  if (cached) return cached;
  try {
    if (!friendCache.value.length || Date.now() - friendCache.loadedAt > 30_000) {
      friendCache.value = (await api.getAllFriends(100, 1)).map(friendView);
      friendCache.loadedAt = Date.now();
    }
  } catch (_) { /* fall through to getUserInfo */ }
  const friend = friendCache.value.find((row) => String(row.userId) === id);
  if (friend?.avatar) {
    userAvatarCache.set(id, friend.avatar);
    return friend.avatar;
  }
  try {
    const info = await api.getUserInfo([id]);
    const profile = info?.changed_profiles?.[id] || {};
    const avatar = profile.avatar || "";
    if (avatar) {
      userAvatarCache.set(id, avatar);
      return avatar;
    }
  } catch (_) { /* hidden profile: leave the avatar empty */ }
  return "";
}

async function resolveThreadAvatar(item) {
  if (item.type === "group") {
    if (!groupCache.has(item.threadId)) {
      try {
        await loadGroupInfo([item.threadId]);
      } catch (_) { /* group info can be private */ }
    }
    return groupCache.get(item.threadId)?.avatar || "";
  }
  return resolveUserAvatar(item.threadId);
}

// Zalo does not always include the display name on a 1:1 message. Resolve the
// full profile once and cache it so the inbox shows the real name and avatar.
const userProfileCache = new Map();

async function resolveUserProfile(userId) {
  const id = String(userId || "");
  if (!id) return { name: "", avatar: "" };
  const cached = userProfileCache.get(id);
  if (cached) return cached;
  let name = "";
  let avatar = "";
  try {
    if (!friendCache.value.length || Date.now() - friendCache.loadedAt > 30_000) {
      friendCache.value = (await api.getAllFriends(100, 1)).map(friendView);
      friendCache.loadedAt = Date.now();
    }
  } catch (_) { /* fall through to getUserInfo */ }
  const friend = friendCache.value.find((row) => String(row.userId) === id);
  if (friend) {
    name = friend.displayName || friend.username || "";
    avatar = friend.avatar || "";
  }
  if (!name || !avatar) {
    try {
      const info = await api.getUserInfo([id]);
      const profile = info?.changed_profiles?.[id] || {};
      name = name || profile.displayName || profile.zaloName || profile.username || "";
      avatar = avatar || profile.avatar || "";
    } catch (_) { /* hidden profile: keep what we have */ }
  }
  const value = { name, avatar };
  userProfileCache.set(id, value);
  return value;
}

async function withTimeout(promise, ms = 4000) {
  try {
    return await Promise.race([
      promise,
      new Promise((resolve) => setTimeout(() => resolve(""), ms)),
    ]);
  } catch (_) {
    return "";
  }
}

async function avatarWithTimeout(item, ms = 4000) {
  return withTimeout(resolveThreadAvatar(item), ms);
}

async function userAvatarWithTimeout(userId, ms = 4000) {
  return withTimeout(resolveUserAvatar(userId), ms);
}

function contactId(type, threadId) {  return `${type === "group" ? "group" : "user"}:${String(threadId)}`;
}

function threadTarget(body) {
  const encoded = String(body.id || "");
  const separator = encoded.indexOf(":");
  const encodedType = separator > 0 ? encoded.slice(0, separator) : "";
  const encodedId = separator > 0 ? encoded.slice(separator + 1) : encoded;
  const typeName = body.type === "group" || encodedType === "group" ? "group" : "user";
  return {
    threadId: String(body.threadId || encodedId || ""),
    typeName,
    type: typeName === "group" ? ThreadType.Group : ThreadType.User,
  };
}

function parsedContent(content) {
  if (typeof content !== "string") return content;
  try {
    const parsed = JSON.parse(content);
    return parsed && typeof parsed === "object" ? parsed : content;
  } catch {
    return content;
  }
}

// Zalo ships sticker artwork as {"id":..,"catId":..,"type":..}; it is native
// platform art, never text, so it must not reach the inbox as a JSON bubble.
function isStickerContent(content, msgType = "") {
  const kind = String(msgType || "").toLowerCase();
  if (kind.includes("sticker")) return true;
  const value = parsedContent(content);
  if (!value || typeof value !== "object") return false;
  const keys = Object.keys(value);
  return keys.length === 3 && "id" in value && "catId" in value && "type" in value
    && !value.href && !value.url;
}

function mediaContent(content, msgType) {
  const value = parsedContent(content);
  if (!value || typeof value !== "object") return null;

  const url = value.href || value.url || value.source || "";
  const thumb = value.thumb || value.thumbnail || url;
  if (!url && !thumb) return null;

  const kind = String(msgType || "").toLowerCase();
  const type = kind.includes("video") ? "video"
    : kind.includes("voice") || kind.includes("audio") ? "audio"
      : kind.includes("photo") || kind.includes("image") || kind.includes("gif") ? "image"
        : "file";

  return {
    type,
    url: String(url || thumb),
    thumb: String(thumb || url),
    title: String(value.title || value.fileName || value.filename || value.description || ""),
  };
}

function mediaExtension(contentType, kind) {
  const known = {
    "image/jpeg": ".jpg", "image/jpg": ".jpg", "image/png": ".png", "image/webp": ".webp",
    "image/gif": ".gif", "video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm",
    "audio/mpeg": ".mp3", "audio/mp4": ".m4a", "audio/ogg": ".ogg", "application/pdf": ".pdf",
  };
  if (known[contentType]) return known[contentType];
  if (kind === "image") return ".jpg";
  if (kind === "video") return ".mp4";
  if (kind === "audio") return ".mp3";
  return ".bin";
}

function textContent(content, msgType = "") {
  const parsed = parsedContent(content);
  const media = mediaContent(parsed, msgType);
  if (media) {
    const title = String(media.title || "").trim();
    if (!title) return "";
    const label = title.toLowerCase();
    const generic = new Set([
      "[image]", "[img]", "[video]", "[audio]", "[attachment]", "[file]",
      "image", "img", "video", "audio", "attachment", "file",
    ]);
    return generic.has(label) ? "" : title;
  }
  if (typeof parsed === "string") return parsed;
  if (parsed == null) return "";
  try {
    return JSON.stringify(parsed);
  } catch {
    return String(parsed);
  }
}

function serializeMessage(message) {
  const data = message.data || {};
  const msgId = String(data.msgId ?? "");
  const cliMsgId = String(data.cliMsgId ?? "");
  const isSelf = Boolean(message.isSelf);
  const sticker = isStickerContent(data.content, data.msgType);
  return {
    id: String(msgId || cliMsgId || `${data.ts}-${message.threadId}`),
    msgId,
    cliMsgId,
    threadId: String(message.threadId),
    type: message.type === ThreadType.Group ? "group" : "user",
    isSelf,
    canRecall: isSelf && Boolean(msgId) && Boolean(cliMsgId),
    recalled: false,
    senderId: String(data.uidFrom || ""),
    senderName: data.dName || "",
    content: sticker ? "" : textContent(data.content, data.msgType),
    rawContent: data.content,
    rawData: data,
    rawMsgType: data.msgType || "text",
    propertyExt: data.propertyExt,
    ttl: data.ttl || 0,
    quote: data.quote || null,
    mentions: data.mentions || null,
    media: mediaContent(data.content, data.msgType),
    sticker,
    msgType: data.msgType || "text",
    ts: Number(data.ts) || Date.now(),
  };
}

function markMessageRecalled(type, threadId, msgId, cliMsgId) {
  const key = `${type}:${threadId}`;
  const items = messageStore.get(key) || [];
  const item = items.find((current) => (
    (msgId && String(current.msgId) === String(msgId))
    || (cliMsgId && String(current.cliMsgId) === String(cliMsgId))
  ));
  if (!item) return false;
  item.content = "Tin nhắn đã được thu hồi";
  item.media = null;
  item.recalled = true;
  item.canRecall = false;
  return true;
}

function storeMessage(message) {
  if (!message?.threadId) return;
  const item = serializeMessage(message);
  if (item.sticker) return;
  const key = `${item.type}:${item.threadId}`;
  const items = messageStore.get(key) || [];
  if (items.some((current) => current.id === item.id)) return;
  items.push(item);
  items.sort((a, b) => a.ts - b.ts);
  while (items.length > MAX_MESSAGES_PER_THREAD) items.shift();
  messageStore.set(key, items);
}

function saveableSession() {
  const context = api.getContext();
  return {
    imei: context.imei,
    cookie: context.cookie.toJSON().cookies,
    userAgent: context.userAgent,
    language: context.language,
  };
}

function retryQr() {
  if (qrRetryPending || !qrRetryAction || typeof qrRetryAction.retry !== "function") {
    return false;
  }
  qrRetryPending = true;
  try {
    qrRetryAction.retry();
  } catch (error) {
    console.error("Could not retry Zalo QR:", error?.message || error);
  } finally {
    setTimeout(() => { qrRetryPending = false; }, 1000);
  }
  return true;
}

async function authenticate() {
  authState = "authenticating";
  authError = "";
  try {
    const session = JSON.parse(await readFile(SESSION_PATH, "utf8"));
    api = await createZaloClient().login(session);
    console.log("Authenticated with saved session.");
  } catch (sessionError) {
    console.log("Saved session is unavailable. Waiting for a QR scan...");
    authState = "waiting_qr";
    api = await createZaloClient().loginQR(
      { qrPath: QR_PATH },
      (event) => {
        qrRetryAction = event.actions || qrRetryAction;
        if (event.type === LoginQRCallbackEventType.QRCodeGenerated) {
          qrAvailable = false;
          event.actions.saveToFile(QR_PATH)
            .then(() => {
              qrAvailable = true;
              authState = "waiting_qr";
              console.log(`Scan the QR image at ${QR_PATH}`);
            })
            .catch((error) => console.error("Could not save QR:", error));
        } else if (event.type === LoginQRCallbackEventType.QRCodeExpired) {
          // zca-js asks the caller to retry after expiry. Without this branch
          // it kept serving the first QR forever.
          void unlink(QR_PATH).catch(() => {});
          qrAvailable = false;
          authState = "waiting_qr";
          retryQr();
        } else if (event.type === LoginQRCallbackEventType.QRCodeScanned) {
          authState = "authenticating";
          qrAvailable = false;
        } else if (event.type === LoginQRCallbackEventType.QRCodeDeclined) {
          authState = "logged_out";
          qrAvailable = false;
          authError = "Đăng nhập Zalo đã bị từ chối trên điện thoại.";
        }
      },
    );
  }

  await writeFile(SESSION_PATH, JSON.stringify(saveableSession(), null, 2), "utf8");
  profile = (await api.fetchAccountInfo()).profile;
  authState = "connected";
  authError = "";
}

function rememberForwardedMessage(id) {
  if (!id || forwardedMessageIds.has(id)) return false;
  forwardedMessageIds.add(id);
  forwardedMessageOrder.push(id);
  while (forwardedMessageOrder.length > 5000) {
    forwardedMessageIds.delete(forwardedMessageOrder.shift());
  }
  return true;
}

async function forwardIncomingMessage(message) {
  const item = serializeMessage(message);
  // Stickers are platform-native art; there is no text or media to persist.
  if (item.sticker || !rememberForwardedMessage(item.id)) return;
  // AnBQ only serves 1:1 conversations. Groups usually contain chatter that
  // the bot cannot turn into a booking, so they are ignored after one notice.
  if (item.type === "group") {
    if (!item.isSelf) await notifyGroupIgnored(item);
    return;
  }
  // selfListen is enabled so the control plane also sees messages the human
  // sends from the Zalo app or another device. The control plane's own sends
  // are echoed too; RecordOperatorOutbound deduplicates those.
  if (item.isSelf) {
    await forwardSelfMessage(item);
    return;
  }
  const profile = await resolveUserProfile(item.threadId);
  const name = profile.name || item.senderName || String(item.threadId);
  // Resolve the avatar from the friend/profile caches, capped so forwarding is
  // never blocked by a slow Zalo profile call.
  const avatar = profile.avatar || await avatarWithTimeout(item);
  const payload = {
    instance_id: INSTANCE_ID,
    contact_id: contactId(item.type, item.threadId),
    contact_name: name,
    contact_avatar: avatar,
    thread_type: "user",
    sender_id: "",
    sender_name: "",
    sender_avatar: "",
    body: item.content,
    platform_message_id: item.id,
    content_type: "text",
  };
  if (item.quote) {
    const quotedId = item.quote.globalMsgId || item.quote.cliMsgId || "";
    if (quotedId) payload.quote_platform_message_id = String(quotedId);
    const quotedText = String(item.quote.msg || "").trim();
    if (quotedText) payload.quote_body = quotedText;
  }
  if (CONTROL_PLANE_FORWARD && item.media?.url) {
    try {
      const response = await fetch(item.media.url, { signal: AbortSignal.timeout(20_000) });
      if (!response.ok) throw new Error(`media HTTP ${response.status}`);
      const bytes = Buffer.from(await response.arrayBuffer());
      const contentType = String(response.headers.get("content-type") || "").split(";")[0].trim().toLowerCase();
      if (bytes.length === 0 || bytes.length > 25 * 1024 * 1024) {
        throw new Error(`media size ${bytes.length}`);
      }
      await mkdir(CHAT_MEDIA_DIR, { recursive: true });
      const extension = mediaExtension(contentType, item.media.type);
      const filename = `zalo-in-${Date.now()}-${randomUUID()}${extension}`;
      await writeFile(path.join(CHAT_MEDIA_DIR, filename), bytes);
      // The control plane ingests the file from its own media directory and
      // stores the derivative; base64 over the webhook body is not used.
      payload.media_path = `chat_media/${filename}`;
      payload.content_type = contentType || (item.media.type === "image" ? "image/jpeg" : "application/octet-stream");
    } catch (error) {
      console.error("Could not forward Zalo media:", error?.message || error);
      if (!payload.body) payload.body = `[${item.media.type || "attachment"}]`;
      payload.content_type = "text";
    }
  }
  try {
    if (CONTROL_PLANE_FORWARD) {
      await requestJson(CONTROL_PLANE_FORWARD, {
        method: "POST",
        headers: { "X-Zalo-JS-Secret": INTERNAL_SECRET },
        body: JSON.stringify(payload),
        timeout: 15_000,
      });
      void acknowledgeIncoming(message);
      return;
    }
    await requestJson(`${PYTHON_API}/zalo_js_event`, {
      method: "POST",
      headers: { "X-Zalo-JS-Secret": INTERNAL_SECRET },
      body: JSON.stringify({
        id: contactId(item.type, item.threadId),
        threadId: item.threadId,
        threadType: item.type,
        name,
        message: item.content,
        mid: item.id,
        type: item.media ? "media" : "text",
        msgType: item.msgType,
      }),
      timeout: 15_000,
    });
  } catch (error) {
    console.error("Could not forward Zalo message to AI:", error?.message || error);
  }
}

async function forwardSelfMessage(item) {
  if (!CONTROL_PLANE_FORWARD) return;
  const payload = {
    kind: "self_message",
    instance_id: INSTANCE_ID,
    contact_id: contactId(item.type, item.threadId),
    thread_type: "user",
    body: item.content,
    platform_message_id: item.id,
    content_type: item.media?.type || "text",
  };
  if (item.quote) {
    const quotedId = item.quote.globalMsgId || item.quote.cliMsgId || "";
    if (quotedId) payload.quote_platform_message_id = String(quotedId);
  }
  try {
    await requestJson(CONTROL_PLANE_FORWARD, {
      method: "POST",
      headers: { "X-Zalo-JS-Secret": INTERNAL_SECRET },
      body: JSON.stringify(payload),
      timeout: 15_000,
    });
  } catch (error) {
    console.error("Could not forward Zalo self message:", error?.message || error);
  }
}

async function acknowledgeIncoming(message) {
  if (!message?.data) return;
  try {
    await api.sendDeliveredEvent(true, message.data, ThreadType.User);
    await api.sendSeenEvent(message.data, ThreadType.User);
  } catch (error) {
    // Seen/delivered is best-effort; a failure must not block message intake.
    console.error("Could not acknowledge Zalo message:", error?.message || error);
  }
}

async function notifyGroupIgnored(item) {
  // Never auto-message group members. The earlier private notice was useful
  // for one person but became spam when the account was in many groups. Group
  // traffic is only recorded as an event for the operator, not answered.
  const target = String(item.senderId || item.threadId || "");
  if (!target) return;
  const now = Date.now();
  const last = groupNoticeAt.get(target) || 0;
  if (now - last < 24 * 60 * 60 * 1000) return;
  groupNoticeAt.set(target, now);
  publishEvent("group_ignored", {
    threadId: item.threadId,
    senderId: item.senderId || "",
  });
}

async function forwardAck(threadId, msgIds, status) {
  if (!CONTROL_PLANE_FORWARD || !threadId) return;
  const ids = (Array.isArray(msgIds) ? msgIds : [msgIds]).map(String).filter(Boolean);
  if (!ids.length) return;
  try {
    await requestJson(CONTROL_PLANE_FORWARD, {
      method: "POST",
      headers: { "X-Zalo-JS-Secret": INTERNAL_SECRET },
      body: JSON.stringify({
        kind: "ack",
        instance_id: INSTANCE_ID,
        contact_id: contactId("user", threadId),
        thread_type: "user",
        platform_message_ids: ids,
        ack_status: status,
      }),
      timeout: 10_000,
    });
  } catch (error) {
    console.error("Could not forward Zalo ack:", error?.message || error);
  }
}

async function forwardReaction(reaction) {
  if (!CONTROL_PLANE_FORWARD || reaction?.isGroup) return;
  const data = reaction?.data || {};
  const target = data.content?.rMsg?.[0]?.gMsgID
    || data.content?.rMsg?.[0]?.cMsgID
    || "";
  const emoji = zaloReactionEmoji(data.content?.rIcon || "");
  if (!target) return;
  try {
    await requestJson(CONTROL_PLANE_FORWARD, {
      method: "POST",
      headers: { "X-Zalo-JS-Secret": INTERNAL_SECRET },
      body: JSON.stringify({
        kind: "reaction",
        instance_id: INSTANCE_ID,
        contact_id: contactId("user", reaction.threadId),
        thread_type: "user",
        platform_message_id: String(target),
        emoji: String(emoji),
        from_self: Boolean(reaction.isSelf),
      }),
      timeout: 10_000,
    });
  } catch (error) {
    console.error("Could not forward Zalo reaction:", error?.message || error);
  }
}

function startListener() {
  api.listener.on("connected", () => {
    listenerConnected = true;
    authState = "connected";
    authError = "";
    publishEvent("status", { connected: true });
    api.listener.requestOldMessages(ThreadType.User);
  });
  api.listener.on("disconnected", () => {
    listenerConnected = false;
    authState = "reconnecting";
    publishEvent("status", { connected: false });
  });
  api.listener.on("message", (message) => {
    // Groups are deliberately not stored or forwarded: AnBQ only serves 1:1
    // chats. forwardIncomingMessage still sends the one-time group notice.
    if (message.type === ThreadType.User) storeMessage(message);
    const item = serializeMessage(message);
    publishEvent("message", {
      threadId: item.threadId,
      type: item.type,
      id: item.id,
      isSelf: item.isSelf,
    });
    void forwardIncomingMessage(message);
  });
  api.listener.on("typing", (typing) => {
    if (typing?.type !== ThreadType.User) return;
    publishEvent("typing", { threadId: String(typing.threadId), uid: String(typing.data?.uid || "") });
  });
  api.listener.on("delivered_messages", (messages) => {
    for (const delivery of messages || []) {
      if (delivery?.type !== ThreadType.User) continue;
      const msgId = delivery.data?.msgId || delivery.data?.realMsgId;
      void forwardAck(String(delivery.threadId), msgId, "delivered");
    }
  });
  api.listener.on("seen_messages", (messages) => {
    for (const seen of messages || []) {
      if (seen?.type !== ThreadType.User) continue;
      const msgId = seen.data?.msgId || seen.data?.realMsgId;
      void forwardAck(String(seen.threadId), msgId, "read");
    }
  });
  api.listener.on("reaction", (reaction) => {
    void forwardReaction(reaction);
  });
  api.listener.on("old_reactions", (reactions) => {
    for (const reaction of reactions || []) void forwardReaction(reaction);
  });
  api.listener.on("undo", (undo) => {
    const type = undo.isGroup ? "group" : "user";
    const data = undo.data || {};
    const recalledMsgId = data.content?.globalMsgId ?? data.realMsgId ?? "";
    const recalledCliMsgId = data.content?.cliMsgId ?? "";
    markMessageRecalled(
      type, String(undo.threadId), recalledMsgId, recalledCliMsgId,
    );
    publishEvent("message", {
      threadId: String(undo.threadId),
      type,
      id: String(recalledMsgId || recalledCliMsgId),
      recalled: true,
    });
  });
  api.listener.on("old_messages", (messages) => {
    for (const message of messages) storeMessage(message);
  });
  api.listener.on("error", (error) => {
    authError = error?.message || String(error);
    console.error("Zalo listener error:", error?.message || error);
  });
  api.listener.start({ retryOnClose: true });
}

function sendJson(response, status, data) {
  const body = JSON.stringify(data);
  response.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Cache-Control": "no-store",
  });
  response.end(body);
}

async function readJson(request) {
  const chunks = [];
  let length = 0;
  for await (const chunk of request) {
    length += chunk.length;
    if (length > MAX_JSON_BODY_BYTES) throw new Error("Request body too large");
    chunks.push(chunk);
  }
  return JSON.parse(Buffer.concat(chunks).toString("utf8"));
}

function validImageSignature(data, type) {
  if (type === "jpeg") return data.length >= 3 && data[0] === 0xff && data[1] === 0xd8 && data[2] === 0xff;
  if (type === "png") return data.length >= 8 && data.subarray(0, 8).equals(Buffer.from("89504e470d0a1a0a", "hex"));
  if (type === "gif") return data.length >= 6 && ["GIF87a", "GIF89a"].includes(data.subarray(0, 6).toString("ascii"));
  return type === "webp" && data.length >= 12
    && data.subarray(0, 4).toString("ascii") === "RIFF"
    && data.subarray(8, 12).toString("ascii") === "WEBP";
}

async function saveOutgoingImage(imageData) {
  const match = /^data:image\/(jpeg|png|gif|webp);base64,([a-z0-9+/]+={0,2})$/i.exec(String(imageData || ""));
  if (!match) throw new Error("Chỉ hỗ trợ ảnh JPG, PNG, GIF hoặc WEBP");
  const type = match[1].toLowerCase();
  const data = Buffer.from(match[2], "base64");
  if (!data.length || data.length > MAX_OUTGOING_IMAGE_BYTES) {
    throw new Error("Ảnh phải nhỏ hơn hoặc bằng 10 MB");
  }
  if (!validImageSignature(data, type)) throw new Error("Dữ liệu ảnh không hợp lệ");
  await mkdir(CHAT_MEDIA_DIR, { recursive: true });
  const extension = type === "jpeg" ? "jpg" : type;
  const filePath = path.join(CHAT_MEDIA_DIR, `chat-upload-${Date.now()}-${randomUUID()}.${extension}`);
  await writeFile(filePath, data, { flag: "wx" });
  return filePath;
}

function outgoingDocument(fileData, suppliedName) {
  const filename = path.basename(String(suppliedName || "").replaceAll("\0", "")).slice(-120);
  const extension = path.extname(filename).slice(1).toLowerCase();
  const allowedMimes = OUTGOING_FILE_TYPES.get(extension);
  const match = /^data:([^;,]+);base64,([a-z0-9+/]+={0,2})$/i.exec(String(fileData || ""));
  if (!filename || !allowedMimes || !match || !allowedMimes.includes(match[1].toLowerCase())) {
    throw new Error("Chỉ hỗ trợ tài liệu PDF, Office, TXT hoặc CSV");
  }
  let data = Buffer.from(match[2], "base64");
  if (!data.length || data.length > MAX_OUTGOING_FILE_BYTES) {
    throw new Error("Tài liệu phải nhỏ hơn hoặc bằng 10 MB");
  }
  const normalized = normalizeOutgoingDocument(data, filename, extension);
  data = normalized.data;
  if (data.length > MAX_OUTGOING_FILE_BYTES) {
    throw new Error("Tài liệu sau khi chuyển đổi phải nhỏ hơn hoặc bằng 10 MB");
  }
  if (!validDocumentSignature(data, normalized.extension)) {
    throw new Error("Nội dung tài liệu không đúng với phần mở rộng của tệp");
  }
  return { data, filename: normalized.filename, metadata: { totalSize: data.length } };
}

function friendView(friend) {
  return {
    userId: String(friend.userId || friend.userKey || ""),
    username: friend.username || "",
    displayName: friend.displayName || friend.zaloName || "Unknown",
    avatar: friend.avatar || "",
  };
}

async function loadGroupInfo(groupIds) {
  const missing = groupIds.filter((groupId) => !groupCache.has(groupId));
  if (!missing.length) return;
  try {
    const result = await api.getGroupInfo(missing);
    for (const [groupId, info] of Object.entries(result.gridInfoMap || {})) {
      groupCache.set(groupId, {
        name: info.name || `Group ${groupId}`,
        avatar: info.avt || info.fullAvt || "",
      });
    }
  } catch (error) {
    console.error("Could not load group info:", error?.message || error);
  }
}

async function getConversations() {
  if (Date.now() - friendCache.loadedAt > 30_000) {
    friendCache.value = (await api.getAllFriends(100, 1)).map(friendView);
    friendCache.loadedAt = Date.now();
  }

  const conversations = new Map();
  for (const friend of friendCache.value) {
    const key = `user:${friend.userId}`;
    const messages = messageStore.get(key) || [];
    const last = messages.at(-1);
    conversations.set(key, {
      threadId: friend.userId,
      type: "user",
      name: friend.displayName,
      username: friend.username,
      avatar: friend.avatar,
      lastMessage: last?.content || "",
      lastTs: last?.ts || 0,
    });
  }

  const groupIds = [...messageStore.keys()]
    .filter((key) => key.startsWith("group:"))
    .map((key) => key.slice("group:".length));
  await loadGroupInfo(groupIds);
  for (const groupId of groupIds) {
    const messages = messageStore.get(`group:${groupId}`) || [];
    const last = messages.at(-1);
    const group = groupCache.get(groupId) || {};
    conversations.set(`group:${groupId}`, {
      threadId: groupId,
      type: "group",
      name: group.name || `Group ${groupId}`,
      username: "Group chat",
      avatar: group.avatar || "",
      lastMessage: last?.content || "",
      lastTs: last?.ts || 0,
    });
  }

  try {
    const states = await requestJson(`${PYTHON_API}/contacts`, { timeout: 10_000 });
    const byId = new Map((Array.isArray(states) ? states : []).map((item) => [String(item.id), item]));
    for (const conversation of conversations.values()) {
      const state = byId.get(contactId(conversation.type, conversation.threadId));
      conversation.ai = state ? {
        enabled: Boolean(state.enabled),
        effectiveEnabled: Boolean(state.effective_enabled),
        hardBlocked: Boolean(state.hard_blocked),
      } : null;
    }
  } catch (error) {
    console.error("Could not load contact AI states:", error?.message || error);
  }

  return [...conversations.values()].sort((a, b) => b.lastTs - a.lastTs);
}

function zaloQuoteFor(typeName, threadId, msgId) {
  if (!msgId) return null;
  const items = messageStore.get(`${typeName}:${threadId}`) || [];
  const stored = items.find((item) => (
    String(item.msgId) === String(msgId) || String(item.id) === String(msgId)
  ));
  if (!stored || !stored.msgId || !stored.cliMsgId) return null;
  return {
    content: stored.rawContent ?? stored.content,
    msgType: stored.rawMsgType || stored.msgType || "text",
    propertyExt: stored.propertyExt,
    uidFrom: stored.senderId,
    msgId: stored.msgId,
    cliMsgId: stored.cliMsgId,
    ts: String(stored.ts),
    ttl: stored.ttl || 0,
  };
}

const ZALO_REACTIONS = new Map([
  ["❤️", "/-heart"], ["❤", "/-heart"], ["👍", "/-strong"], ["😆", ":>"],
  ["😮", ":o"], ["😢", ":-(("], ["😠", ":-h"], ["😘", ":-*"],
  ["😂", ":')"], ["💩", "/-shit"], ["🌹", "/-rose"], ["💔", "/-break"],
  ["👎", "/-weak"], ["😍", ";xx"], ["😕", ";-/"], ["😉", ";-)"],
  ["🎉", "/-bd"], ["🙏", "_()_"], ["👌", "/-ok"], ["✌️", "/-v"],
  ["😎", "x-)"], ["🤓", "8-)"], ["😴", "|-)"], ["👏", ":handclap"],
]);
const ZALO_REACTION_EMOJI = new Map(
  [...ZALO_REACTIONS.entries()].map(([emoji, code]) => [code, emoji]),
);

function zaloReactionEmoji(icon) {
  const value = String(icon || "").trim();
  if (!value) return "";
  return ZALO_REACTION_EMOJI.get(value) || value;
}

function zaloReactionCode(emoji) {
  const value = String(emoji || "").trim();
  if (!value) return "";
  return ZALO_REACTIONS.get(value) || value;
}

async function handleApi(request, response, url) {
  if (request.method === "GET" && url.pathname === "/api/events") {
    openEventStream(request, response);
    return;
  }

  if (request.method === "POST" && url.pathname === "/api/qr/refresh") {
    try {
      await unlink(QR_PATH).catch(() => {});
      qrAvailable = false;
      authState = "waiting_qr";
      const retried = retryQr();
      return sendJson(response, 200, { ok: true, retried });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không tạo lại được mã QR" });
    }
  }

  if (request.method === "GET" && url.pathname === "/api/status") {
    return sendJson(response, 200, {
      ok: true,
      authenticated: Boolean(api),
      state: authState,
      error: authError,
      qrAvailable,
      connected: listenerConnected,
      profile: {
        userId: profile?.userId || "",
        globalId: profile?.globalId || "",
        displayName: profile?.displayName || "",
        zaloName: profile?.zaloName || "",
        username: profile?.username || "",
        phoneNumber: profile?.phoneNumber || "",
        avatar: profile?.avatar || "",
      },
    });
  }

  if (request.method === "GET" && url.pathname === "/api/ai/status") {
    try {
      const selectedContact = String(url.searchParams.get("contactId") || "");
      const system = await requestJson(`${PYTHON_API}/system_status`, { timeout: 10_000 });
      const contact = selectedContact
        ? await requestJson(`${PYTHON_API}/ai_status/${encodeURIComponent(selectedContact)}`, { timeout: 10_000 })
        : null;
      return sendJson(response, 200, {
        globalEnabled: Boolean(system.global_ai_enabled),
        nightModeEnabled: Boolean(system.night_mode_enabled),
        mode: system.mode || "day",
        dayStart: system.day_start || "",
        dayEnd: system.day_end || "",
        contact,
      });
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "AI backend is unavailable" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/ai/global") {
    try {
      const body = await readJson(request);
      const result = await requestJson(`${PYTHON_API}/global_ai_status`, {
        method: "POST",
        body: JSON.stringify({ enabled: Boolean(body.enabled) }),
        timeout: 10_000,
      });
      return sendJson(response, 200, result);
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "Could not change global AI" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/ai/contact") {
    try {
      const body = await readJson(request);
      const id = String(body.id || "");
      if (!id) return sendJson(response, 400, { error: "id is required" });
      const result = await requestJson(`${PYTHON_API}/ai_status`, {
        method: "POST",
        body: JSON.stringify({ id, enabled: Boolean(body.enabled) }),
        timeout: 10_000,
      });
      return sendJson(response, 200, result);
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "Could not change contact AI" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/ai/hard-block") {
    try {
      const body = await readJson(request);
      const id = String(body.id || "");
      if (!id) return sendJson(response, 400, { error: "id is required" });
      const result = await requestJson(`${PYTHON_API}/ai_hard_block`, {
        method: "POST",
        body: JSON.stringify({ id, blocked: Boolean(body.blocked) }),
        timeout: 10_000,
      });
      return sendJson(response, 200, result);
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "Could not change AI block" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/ai/bulk") {
    try {
      const body = await readJson(request);
      const ids = [...new Set(
        (Array.isArray(body.ids) ? body.ids : [])
          .map((value) => String(value || "").trim())
          .filter(Boolean),
      )];
      const action = String(body.action || "").trim();
      const allowed = new Set(["enable_ai", "disable_ai", "hard_block", "hard_unblock"]);
      if (!ids.length || ids.length > 1000 || !allowed.has(action)) {
        return sendJson(response, 400, { error: "Danh sách hoặc thao tác không hợp lệ" });
      }
      const result = await requestJson(`${PYTHON_API}/contacts_bulk`, {
        method: "POST",
        body: JSON.stringify({ ids, action }),
        timeout: 30_000,
      });
      return sendJson(response, 200, result);
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "Không thực thi được thao tác AI" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/ai/night-mode") {
    try {
      const body = await readJson(request);
      const result = await requestJson(`${PYTHON_API}/night_mode_status`, {
        method: "POST",
        body: JSON.stringify({ enabled: Boolean(body.enabled) }),
        timeout: 10_000,
      });
      return sendJson(response, 200, result);
    } catch (error) {
      return sendJson(response, 502, { error: error?.message || "Could not change night mode" });
    }
  }

  if (!api) {
    return sendJson(response, 503, {
      error: authState === "waiting_qr" ? "Scan the Zalo QR code to continue" : (authError || "Zalo is not connected"),
      state: authState,
      qrAvailable,
    });
  }

  if (request.method === "GET" && url.pathname === "/api/friends") {
    if (Date.now() - friendCache.loadedAt > 30_000) {
      friendCache.value = (await api.getAllFriends(100, 1)).map(friendView);
      friendCache.loadedAt = Date.now();
    }
    return sendJson(response, 200, { friends: friendCache.value });
  }

  if (request.method === "GET" && url.pathname === "/api/conversations") {
    return sendJson(response, 200, { conversations: await getConversations() });
  }

  if (request.method === "GET" && url.pathname === "/api/messages") {
    const threadId = url.searchParams.get("threadId");
    const type = url.searchParams.get("type") === "group" ? "group" : "user";
    if (!threadId) return sendJson(response, 400, { error: "threadId is required" });
    return sendJson(response, {
      user: 200,
      group: 200,
    }[type], { messages: messageStore.get(`${type}:${threadId}`) || [] });
  }

  if (request.method === "POST" && url.pathname === "/api/send") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      const threadId = target.threadId;
      const message = String(body.message || "").trim();
      const attachment = String(body.filePath || "").trim();
      const imageData = String(body.imageData || "").trim();
      const fileData = String(body.fileData || "").trim();
      const quote = zaloQuoteFor(target.typeName, threadId,
        String(body.quoteMsgId || body.replyToMessageId || ""));
      const tagName = String(body.tagName || "").trim();
      const mentions = [];
      let outgoingMessage = message;
      if (tagName) {
        outgoingMessage = `@${tagName} ${message}`.trim();
        mentions.push({ pos: 0, uid: threadId, len: tagName.length + 2 });
      }
      if (Array.isArray(body.mentions)) {
        for (const mention of body.mentions) {
          const uid = String(mention?.uid || "").trim();
          const pos = Number(mention?.pos || 0);
          const len = Number(mention?.len || 0);
          if (uid && pos >= 0 && len > 0) mentions.push({ uid, pos, len });
        }
      }
      if (!threadId || (!outgoingMessage && !attachment && !imageData && !fileData)) {
        return sendJson(response, 400, { error: "Hãy chọn hội thoại và nhập tin nhắn hoặc chọn tệp" });
      }
      if ([...outgoingMessage].length > MAX_OUTGOING_MESSAGE_CHARS) {
        return sendJson(response, 400, { error: "message is too long" });
      }
      if ([attachment, imageData, fileData].filter(Boolean).length > 1) {
        return sendJson(response, 400, { error: "Chỉ gửi một ảnh hoặc tệp trong mỗi tin nhắn" });
      }
      let attachmentSource = "";
      let temporaryUpload = false;
      if (attachment) {
        const filePath = path.resolve(attachment);
        const allowed = [
          path.join(BOT_ROOT, "media"),
          path.join(BOT_ROOT, "chat_media"),
          // The Go worker stores derivatives in <bot_root>/data/chat_media.
          path.resolve(ROOT, "..", "..", "..", "data", "chat_media"),
          CHAT_MEDIA_DIR,
        ].some((directory) => filePath.startsWith(`${path.resolve(directory)}${path.sep}`));
        if (!allowed || !existsSync(filePath)) {
          return sendJson(response, 400, { error: "attachment path is not allowed" });
        }
        attachmentSource = filePath;
      } else if (imageData) {
        attachmentSource = await saveOutgoingImage(imageData);
        temporaryUpload = true;
      } else if (fileData) {
        attachmentSource = outgoingDocument(fileData, body.filename);
      }
      try {
        const result = await api.sendMessage({
          msg: outgoingMessage,
          ...(quote ? { quote } : {}),
          ...(mentions.length ? { mentions } : {}),
          ...(attachmentSource ? { attachments: [attachmentSource] } : {}),
        }, threadId, target.type);
        return sendJson(response, 200, { ok: true, result });
      } finally {
        if (temporaryUpload && typeof attachmentSource === "string") await unlink(attachmentSource).catch(() => {});
      }
    } catch (error) {
      const detail = error?.message || "send failed";
      const status = /too large|10 MB/i.test(detail) ? 413
        : /hỗ trợ|không hợp lệ|không đúng/i.test(detail) ? 400
          : 500;
      return sendJson(response, status, { error: detail });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/react") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      const msgId = String(body.msgId || body.messageId || "");
      if (!target.threadId || !msgId) {
        return sendJson(response, 400, { error: "Thiếu hội thoại hoặc tin nhắn cần thả cảm xúc" });
      }
      const items = messageStore.get(`${target.typeName}:${target.threadId}`) || [];
      const stored = items.find((item) => String(item.msgId) === msgId || String(item.id) === msgId);
      if (!stored?.cliMsgId) {
        return sendJson(response, 404, { error: "Không tìm thấy tin nhắn để thả cảm xúc" });
      }
      const icon = zaloReactionCode(body.icon || body.emoji || "");
      const result = await api.addReaction(icon, {
        data: { msgId: String(stored.msgId), cliMsgId: String(stored.cliMsgId) },
        threadId: target.threadId,
        type: target.type,
      });
      if (stored) stored.reaction = icon;
      return sendJson(response, 200, { ok: true, result, icon });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không thả được cảm xúc" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/typing") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      if (!target.threadId) {
        return sendJson(response, 400, { error: "Thiếu hội thoại" });
      }
      const result = await api.sendTypingEvent(target.threadId, target.type);
      return sendJson(response, 200, { ok: true, result });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không gửi được trạng thái đang nhập" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/seen") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      const msgId = String(body.msgId || body.messageId || "");
      if (!target.threadId || !msgId) {
        return sendJson(response, 400, { error: "Thiếu hội thoại hoặc tin nhắn" });
      }
      const items = messageStore.get(`${target.typeName}:${target.threadId}`) || [];
      const stored = items.find((item) => String(item.msgId) === msgId || String(item.id) === msgId);
      if (!stored) {
        return sendJson(response, 404, { error: "Không tìm thấy tin nhắn" });
      }
      const result = await api.sendSeenEvent(stored.rawData || stored, target.type);
      return sendJson(response, 200, { ok: true, result });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không gửi được trạng thái đã xem" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/delivered") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      const msgId = String(body.msgId || body.messageId || "");
      if (!target.threadId || !msgId) {
        return sendJson(response, 400, { error: "Thiếu hội thoại hoặc tin nhắn" });
      }
      const items = messageStore.get(`${target.typeName}:${target.threadId}`) || [];
      const stored = items.find((item) => String(item.msgId) === msgId || String(item.id) === msgId);
      if (!stored) {
        return sendJson(response, 404, { error: "Không tìm thấy tin nhắn" });
      }
      const result = await api.sendDeliveredEvent(true, stored.rawData || stored, target.type);
      return sendJson(response, 200, { ok: true, result });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không gửi được trạng thái đã nhận" });
    }
  }

  if (request.method === "POST" && url.pathname === "/api/recall") {
    try {
      const body = await readJson(request);
      const target = threadTarget(body);
      const msgId = String(body.msgId ?? "");
      let cliMsgId = String(body.cliMsgId ?? "");
      if (!target.threadId || !msgId) {
        return sendJson(response, 400, { error: "Thiếu ID tin nhắn cần thu hồi" });
      }

      const items = messageStore.get(`${target.typeName}:${target.threadId}`) || [];
      const stored = items.find((item) => (
        item.isSelf
        && !item.recalled
        && String(item.msgId) === msgId
        && (!cliMsgId || String(item.cliMsgId) === cliMsgId)
      ));
      if (stored?.cliMsgId) cliMsgId = String(stored.cliMsgId);
      if (!stored || !cliMsgId) {
        return sendJson(response, 404, { error: "Không tìm thấy tin nhắn có thể thu hồi" });
      }

      const result = await api.undo({ msgId, cliMsgId }, target.threadId, target.type);
      markMessageRecalled(target.typeName, target.threadId, msgId, cliMsgId);
      publishEvent("message", {
        threadId: target.threadId,
        type: target.typeName,
        id: stored.id,
        recalled: true,
      });
      return sendJson(response, 200, { ok: true, result });
    } catch (error) {
      return sendJson(response, 500, { error: error?.message || "Không thu hồi được tin nhắn" });
    }
  }

  return false;
}

function shutdown() {
  if (shuttingDown) return;
  shuttingDown = true;
  try {
    api?.listener.stop();
  } catch {
    // The listener may already be closed.
  }
  for (const response of eventStreams) response.end();
  eventStreams.clear();
  if (webServer) {
    webServer.close(() => process.exit(0));
  } else {
    process.exit(0);
  }
}

function watchPythonParent() {
  if (process.env.ZALO_PARENT_WATCH !== "1") return;
  process.stdin.resume();
  process.stdin.on("end", shutdown);
  process.stdin.on("close", shutdown);
}

const mimeTypes = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".png": "image/png",
};

async function serveStatic(response, urlPath) {
  const requested = urlPath === "/" ? "/index.html" : urlPath;
  const relative = decodeURIComponent(requested).replace(/^\/+/, "");
  const filePath = path.resolve(PUBLIC_DIR, relative);
  if (!filePath.startsWith(`${path.resolve(PUBLIC_DIR)}${path.sep}`)) {
    response.writeHead(403);
    return response.end("Forbidden");
  }
  try {
    const body = await readFile(filePath);
    response.writeHead(200, {
      "Content-Type": mimeTypes[path.extname(filePath)] || "application/octet-stream",
      "Cache-Control": "no-store",
    });
    response.end(body);
  } catch {
    response.writeHead(404);
    response.end("Not found");
  }
}

async function main() {
  webServer = http.createServer(async (request, response) => {
    try {
      if (!isLocalBrowserRequest(request)) {
        response.writeHead(403, { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store" });
        response.end("Forbidden");
        return;
      }
      const url = new URL(request.url, `http://${HOST}:${PORT}`);
      if (request.method === "GET" && url.pathname === "/qr.png") {
        try {
          const body = await readFile(QR_PATH);
          response.writeHead(200, { "Content-Type": "image/png", "Cache-Control": "no-store" });
          return response.end(body);
        } catch {
          return sendJson(response, 404, { error: "QR code is not ready" });
        }
      }
      if (url.pathname.startsWith("/api/")) {
        const handled = await handleApi(request, response, url);
        if (handled !== false) return;
      }
      await serveStatic(response, url.pathname);
    } catch (error) {
      console.error(error);
      if (!response.headersSent) sendJson(response, 500, { error: "server error" });
      else response.end();
    }
  });

  webServer.listen(PORT, HOST, () => {
    console.log(`Zalo web UI: http://${HOST}:${PORT}`);
  });
  watchPythonParent();

  try {
    await authenticate();
    startListener();
  } catch (error) {
    api = undefined;
    listenerConnected = false;
    authState = "error";
    authError = error?.message || String(error);
    console.error("Zalo authentication failed:", authError);
    // The QR login promise rejects after its timeout if nobody scans. Retry
    // automatically (new QR each round) instead of dying in the error state.
    setTimeout(() => main(), 15000);
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
