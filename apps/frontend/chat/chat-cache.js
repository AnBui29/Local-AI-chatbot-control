// Browser-side chat cache (messages, conversations + media blobs) backed by
// IndexedDB. The chat opens from the cache instantly, then the app revalidates
// with the server (stale-while-revalidate). Everything is namespaced per user
// and can be cleared on logout. No network dependency: if IndexedDB is
// unavailable the helpers resolve to empty results.
(function () {
  "use strict";

  const DB_NAME = "bcp-chat-cache";
  const DB_VERSION = 2;
  const SCHEMA_VERSION = 3;
  const MESSAGE_TTL_MS = 7 * 24 * 60 * 60 * 1000;
  const MEDIA_TTL_MS = 7 * 24 * 60 * 60 * 1000;
  const CONVERSATION_TTL_MS = 7 * 24 * 60 * 60 * 1000;
  const MAX_MESSAGES = 5000;
  const MAX_MEDIA = 2000;
  const MAX_BYTES = 200 * 1024 * 1024;
  const STORES = ["messages", "conversations", "media", "meta"];
  let dbPromise = null;

  function openDB() {
    if (dbPromise) return dbPromise;
    dbPromise = new Promise((resolve, reject) => {
      if (!("indexedDB" in window)) {
        reject(new Error("indexedDB unavailable"));
        return;
      }
      const request = indexedDB.open(DB_NAME, DB_VERSION);
      request.onupgradeneeded = (event) => {
        const db = request.result;
        // Schema v1 already shipped messages + media; drop them so the v2
        // layout starts clean instead of reading half-shaped rows.
        if (event.oldVersion && event.oldVersion < DB_VERSION) {
          for (const name of Array.from(db.objectStoreNames)) db.deleteObjectStore(name);
        }
        if (!db.objectStoreNames.contains("messages")) {
          const store = db.createObjectStore("messages", { keyPath: "key" });
          store.createIndex("conversation", "conversation", { unique: false });
        }
        if (!db.objectStoreNames.contains("conversations")) {
          db.createObjectStore("conversations", { keyPath: "key" });
        }
        if (!db.objectStoreNames.contains("media")) {
          db.createObjectStore("media", { keyPath: "key" });
        }
        if (!db.objectStoreNames.contains("meta")) {
          db.createObjectStore("meta", { keyPath: "key" });
        }
      };
      request.onsuccess = () => {
        const db = request.result;
        ensureSchema(db).then(() => resolve(db)).catch(() => resolve(db));
      };
      request.onerror = () => reject(request.error);
    }).catch(() => null);
    return dbPromise;
  }

  // A stored schemaVersion lets a future layout change wipe stale rows instead
  // of reading half-shaped data.
  async function ensureSchema(db) {
    let record = null;
    try {
      record = await reqPromise(db.transaction("meta", "readonly").objectStore("meta").get("__schema__"));
    } catch (_error) {
      return;
    }
    if (record && record.schemaVersion === SCHEMA_VERSION) return;
    for (const name of ["messages", "conversations", "media"]) {
      const tx = db.transaction(name, "readwrite");
      tx.objectStore(name).clear();
      await done(tx);
    }
    const tx = db.transaction("meta", "readwrite");
    tx.objectStore("meta").put({ key: "__schema__", schemaVersion: SCHEMA_VERSION, updatedAt: Date.now() });
    await done(tx);
  }

  function reqPromise(request) {
    return new Promise((resolve, reject) => {
      request.onsuccess = () => resolve(request.result);
      request.onerror = () => reject(request.error);
    });
  }

  function done(tx) {
    return new Promise((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
      tx.onabort = () => reject(tx.error);
    });
  }

  // lastSyncAt/schemaVersion per user, mirroring the meta store design.
  function touchMeta(db, userId) {
    if (!userId) return Promise.resolve();
    const tx = db.transaction("meta", "readwrite");
    tx.objectStore("meta").put({
      key: userId,
      user: userId,
      schemaVersion: SCHEMA_VERSION,
      lastSyncAt: Date.now(),
    });
    return done(tx).catch(() => {});
  }

  async function putMessages(userId, conversationId, messages) {
    if (!userId || !conversationId || !Array.isArray(messages) || !messages.length) return;
    const db = await openDB();
    if (!db) return;
    const tx = db.transaction("messages", "readwrite");
    const store = tx.objectStore("messages");
    const conversation = `${userId}|${conversationId}`;
    const cachedAt = Date.now();
    for (const message of messages) {
      if (!message || !message.id) continue;
      store.put({ key: `${conversation}|${message.id}`, conversation, user: userId, message, cachedAt });
    }
    await done(tx);
    touchMeta(db, userId);
  }

  async function removeMessage(userId, conversationId, messageId) {
    if (!userId || !conversationId || !messageId) return;
    const db = await openDB();
    if (!db) return;
    const tx = db.transaction("messages", "readwrite");
    tx.objectStore("messages").delete(`${userId}|${conversationId}|${messageId}`);
    await done(tx);
  }

  async function getMessages(userId, conversationId, limit = 50) {
    if (!userId || !conversationId) return [];
    const db = await openDB();
    if (!db) return [];
    const store = db.transaction("messages", "readonly").objectStore("messages");
    const rows = await reqPromise(store.index("conversation").getAll(`${userId}|${conversationId}`));
    rows.sort((a, b) => compareMessages(a.message, b.message));
    return rows.slice(-Math.max(1, limit)).map((row) => row.message);
  }

  function compareMessages(a, b) {
    const left = String((a && a.created_at) || "");
    const right = String((b && b.created_at) || "");
    if (left !== right) return left.localeCompare(right);
    return String((a && a.id) || "").localeCompare(String((b && b.id) || ""));
  }

  async function putConversations(userId, conversations) {
    if (!userId || !Array.isArray(conversations) || !conversations.length) return;
    const db = await openDB();
    if (!db) return;
    const tx = db.transaction("conversations", "readwrite");
    const store = tx.objectStore("conversations");
    const cachedAt = Date.now();
    for (const conversation of conversations) {
      if (!conversation || !conversation.id) continue;
      store.put({ key: `${userId}|${conversation.id}`, user: userId, conversation, cachedAt });
    }
    await done(tx);
    touchMeta(db, userId);
  }

  async function getConversations(userId) {
    if (!userId) return [];
    const db = await openDB();
    if (!db) return [];
    const rows = await reqPromise(db.transaction("conversations", "readonly").objectStore("conversations").getAll());
    return rows
      .filter((row) => row.user === userId)
      .sort((a, b) => String(b.conversation?.last_message_at || "").localeCompare(String(a.conversation?.last_message_at || "")))
      .map((row) => row.conversation);
  }

  async function putMedia(userId, ref, blob) {
    if (!userId || !ref || !blob) return;
    const db = await openDB();
    if (!db) return;
    const tx = db.transaction("media", "readwrite");
    tx.objectStore("media").put({
      key: `${userId}|${ref}`,
      user: userId,
      ref,
      blob,
      type: blob.type || "",
      size: Number(blob.size) || 0,
      cachedAt: Date.now(),
    });
    await done(tx);
    touchMeta(db, userId);
  }

  async function getMedia(userId, ref) {
    if (!userId || !ref) return null;
    const db = await openDB();
    if (!db) return null;
    const row = await reqPromise(db.transaction("media", "readonly").objectStore("media").get(`${userId}|${ref}`));
    return row && row.blob ? row.blob : null;
  }

  async function clearUser(userId) {
    if (!userId) return;
    const db = await openDB();
    if (!db) return;
    for (const name of STORES) {
      const tx = db.transaction(name, "readwrite");
      const store = tx.objectStore(name);
      const keys = await reqPromise(store.getAllKeys());
      for (const key of keys) {
        if (String(key) === userId || String(key).startsWith(`${userId}|`)) store.delete(key);
      }
      await done(tx);
    }
  }

  // trimStore drops expired rows and, when a row cap is set, the least recently
  // written rows (LRU by cachedAt).
  async function trimStore(db, name, ttl, maxRows) {
    const tx = db.transaction(name, "readwrite");
    const store = tx.objectStore(name);
    const rows = await reqPromise(store.getAll());
    const now = Date.now();
    const keep = [];
    for (const row of rows) {
      if (now - (row.cachedAt || 0) > ttl) store.delete(row.key);
      else keep.push(row);
    }
    if (maxRows && keep.length > maxRows) {
      keep.sort((a, b) => (a.cachedAt || 0) - (b.cachedAt || 0));
      const drop = keep.length - maxRows;
      for (let index = 0; index < drop; index++) store.delete(keep[index].key);
    }
    await done(tx);
  }

  // enforceQuota evicts the oldest cached rows (media first by size, then
  // anything older) once the origin exceeds the byte budget.
  async function enforceQuota(db) {
    if (!navigator.storage || typeof navigator.storage.estimate !== "function") return;
    let usage = 0;
    try {
      const estimate = await navigator.storage.estimate();
      usage = Number(estimate && estimate.usage) || 0;
    } catch (_error) {
      return;
    }
    if (usage <= MAX_BYTES) return;
    let overflow = usage - MAX_BYTES + Math.floor(MAX_BYTES * 0.2);
    const rows = [];
    for (const name of ["media", "messages", "conversations"]) {
      const all = await reqPromise(db.transaction(name, "readonly").objectStore(name).getAll());
      for (const row of all) {
        rows.push({
          name,
          key: row.key,
          cachedAt: row.cachedAt || 0,
          size: Number(row.size) || Number(row.blob && row.blob.size) || 2048,
        });
      }
    }
    rows.sort((a, b) => a.cachedAt - b.cachedAt);
    const byStore = new Map();
    for (const row of rows) {
      if (overflow <= 0) break;
      if (!byStore.has(row.name)) byStore.set(row.name, []);
      byStore.get(row.name).push(row.key);
      overflow -= row.size;
    }
    for (const [name, keys] of byStore) {
      const tx = db.transaction(name, "readwrite");
      const store = tx.objectStore(name);
      for (const key of keys) store.delete(key);
      await done(tx);
    }
  }

  async function prune() {
    const db = await openDB();
    if (!db) return;
    await trimStore(db, "messages", MESSAGE_TTL_MS, MAX_MESSAGES);
    await trimStore(db, "conversations", CONVERSATION_TTL_MS, 0);
    await trimStore(db, "media", MEDIA_TTL_MS, MAX_MEDIA);
    await enforceQuota(db);
  }

  window.ChatCache = {
    putMessages,
    getMessages,
    removeMessage,
    putConversations,
    getConversations,
    putMedia,
    getMedia,
    clearUser,
    prune,
  };
})();
