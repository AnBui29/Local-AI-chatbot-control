package store

// Schema is the additive schema shared with the Python AI service. Table and
// column names must never be renamed.
const Schema = `
CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'user')),
    status TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'disabled')),
    session_version INTEGER NOT NULL DEFAULT 1,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    lock_level INTEGER NOT NULL DEFAULT 0,
    lock_count INTEGER NOT NULL DEFAULT 0,
    locked_until TEXT NOT NULL DEFAULT '',
    last_failed_at TEXT NOT NULL DEFAULT '',
    click_violations INTEGER NOT NULL DEFAULT 0,
    click_blocked INTEGER NOT NULL DEFAULT 0,
    click_blocked_at TEXT NOT NULL DEFAULT '',
    click_block_reason TEXT NOT NULL DEFAULT '',
    click_last_action TEXT NOT NULL DEFAULT '',
    click_last_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_login_at TEXT
);

CREATE INDEX IF NOT EXISTS idx_users_role_status
    ON users (role, status);

CREATE TABLE IF NOT EXISTS auth_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    event TEXT NOT NULL,
    ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_auth_events_user_created
    ON auth_events (user_id, created_at);

CREATE TABLE IF NOT EXISTS registration_ip_limits (
    ip         TEXT PRIMARY KEY,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_registration_ip_limits_created
    ON registration_ip_limits (created_at);

CREATE TABLE IF NOT EXISTS email_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('verify', 'reset')),
    token_hash TEXT NOT NULL UNIQUE,
    email TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL,
    used_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_email_tokens_user_kind
    ON email_tokens (user_id, kind);

CREATE TABLE IF NOT EXISTS mail_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    smtp_host TEXT NOT NULL DEFAULT 'smtp.gmail.com',
    smtp_port INTEGER NOT NULL DEFAULT 587,
    smtp_user TEXT NOT NULL DEFAULT '',
    from_name TEXT NOT NULL DEFAULT '',
    mail_from TEXT NOT NULL DEFAULT '',
    daily_limit INTEGER NOT NULL DEFAULT 100,
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS mail_usage (
    day TEXT PRIMARY KEY,
    sent INTEGER NOT NULL DEFAULT 0
);

-- System-wide Meta app configuration for the Facebook/Messenger channel.
-- App ID and Verify Token are public; App Secret and the admin token live in
-- the encrypted secrets store. Single row, id = 1.
CREATE TABLE IF NOT EXISTS facebook_app_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    app_id TEXT NOT NULL DEFAULT '',
    verify_token TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

-- Page -> bot binding for the shared app webhook. Meta delivers every Page's
-- entries to one app callback, so this table routes each entry to the bot that
-- owns that Page.
CREATE TABLE IF NOT EXISTS messenger_pages (
    page_id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL DEFAULT '',
    instance_id TEXT NOT NULL DEFAULT '',
    page_name TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_messenger_pages_bot
    ON messenger_pages (bot_id);

-- Per-recipient daily cap for password-reset mails, independent of account
-- and source IP so one mailbox cannot be mail-bombed from anywhere.
CREATE TABLE IF NOT EXISTS email_reset_usage (
    email TEXT NOT NULL,
    day TEXT NOT NULL,
    sent INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (email, day)
);

CREATE TABLE IF NOT EXISTS gowa_instances (
    owner_id TEXT PRIMARY KEY,
    port INTEGER NOT NULL UNIQUE,
    data_dir TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS proxy_gowa_instances (
    proxy_id TEXT PRIMARY KEY,
    port INTEGER NOT NULL UNIQUE,
    data_dir TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS proxies (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    scheme TEXT NOT NULL DEFAULT 'http',
    host TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '',
    password TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    country_code TEXT NOT NULL DEFAULT '',
    country_name TEXT NOT NULL DEFAULT '',
    exit_ip TEXT NOT NULL DEFAULT '',
    latency_ms INTEGER NOT NULL DEFAULT 0,
    checked_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_proxies_owner ON proxies (owner_id);

-- Manual payment instructions. Single row, id = 1. The admin pastes the
-- receiving name, the transfer memo format and the PayPal payment link; the
-- page shows them to the customer, who pays and reports back manually.
CREATE TABLE IF NOT EXISTS payment_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0,
    payee_name TEXT NOT NULL DEFAULT '',
    bank_name TEXT NOT NULL DEFAULT '',
    account_number TEXT NOT NULL DEFAULT '',
    transfer_note TEXT NOT NULL DEFAULT '',
    paypal_link TEXT NOT NULL DEFAULT '',
    paypal_name TEXT NOT NULL DEFAULT '',
    momo_number TEXT NOT NULL DEFAULT '',
    momo_name TEXT NOT NULL DEFAULT '',
    usdt_network TEXT NOT NULL DEFAULT '',
    usdt_address TEXT NOT NULL DEFAULT '',
    usdt_name TEXT NOT NULL DEFAULT '',
    binance_pay_uid TEXT NOT NULL DEFAULT '',
    binance_pay_name TEXT NOT NULL DEFAULT '',
    support_contact TEXT NOT NULL DEFAULT '',
    instructions TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS media_assets (
    reference TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    FOREIGN KEY (owner_id) REFERENCES users(id)
);

CREATE INDEX IF NOT EXISTS idx_media_assets_owner
    ON media_assets (owner_id);

CREATE TABLE IF NOT EXISTS bots (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    platform TEXT NOT NULL,
    transport TEXT NOT NULL,
    login_mode TEXT NOT NULL DEFAULT 'qr',
    enabled INTEGER NOT NULL DEFAULT 0,
    activity_status TEXT NOT NULL DEFAULT 'disabled',
    login_status TEXT NOT NULL DEFAULT 'logged_out',
    instance_id TEXT NOT NULL UNIQUE,
    auth_dir TEXT NOT NULL,
    worker_port INTEGER,
    proxy_id TEXT NOT NULL DEFAULT '',
    login_proxy_id TEXT NOT NULL DEFAULT '',
    provider_priority TEXT NOT NULL DEFAULT '[]',
    feature_flags_json TEXT NOT NULL DEFAULT '{}',
    startup_progress INTEGER NOT NULL DEFAULT 0,
    startup_stage TEXT,
    expires_at TEXT NOT NULL DEFAULT '',
    login_failures INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS bot_configs (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    slot INTEGER NOT NULL,
    name TEXT NOT NULL,
    persona TEXT NOT NULL DEFAULT '',
    knowledge TEXT NOT NULL DEFAULT '',
    service_prices_json TEXT NOT NULL DEFAULT '[]',
    plugins_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots(id),
    UNIQUE (bot_id, slot)
);

CREATE TABLE IF NOT EXISTS conversations (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    contact_id TEXT NOT NULL,
    contact_name TEXT,
    contact_avatar TEXT,
    platform TEXT NOT NULL,
    last_message_at TEXT,
    unread_count INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'open',
    ai_generation INTEGER NOT NULL DEFAULT 0,
    coalesce_deadline TEXT,
    FOREIGN KEY (bot_id) REFERENCES bots(id),
    UNIQUE (bot_id, contact_id)
);

CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    direction TEXT NOT NULL CHECK (direction IN ('inbound', 'outbound')),
    source TEXT NOT NULL CHECK (source IN ('contact', 'bot', 'operator')),
    content_type TEXT NOT NULL DEFAULT 'text',
    body TEXT,
    media_ref TEXT,
    media_preview_ref TEXT,
    parts_json TEXT,
    media_status TEXT NOT NULL DEFAULT 'none',
    media_source TEXT,
  media_meta_json TEXT,
  media_width INTEGER,
  media_height INTEGER,
  send_status TEXT CHECK (
        send_status IS NULL OR send_status IN ('pending', 'sent', 'delivered', 'read', 'failed')
    ),
    send_error_code TEXT,
    send_error_message TEXT,
    provider_used TEXT,
    provider_attempts TEXT,
    reply_to_message_id TEXT,
    quoted_message_id TEXT,
    client_token TEXT,
    latency_ms INTEGER,
    attempt INTEGER NOT NULL DEFAULT 1,
    platform_message_id TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT,
    FOREIGN KEY (conversation_id) REFERENCES conversations(id)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_platform_dedup
    ON messages (conversation_id, platform_message_id)
    WHERE platform_message_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_reply_dedup
    ON messages (reply_to_message_id)
    WHERE reply_to_message_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS message_dedup (
    key TEXT PRIMARY KEY,
    message_id TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS client_tokens (
    client_token TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS providers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    base_url TEXT,
    model TEXT,
    priority INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    builtin INTEGER NOT NULL DEFAULT 0,
    health_state TEXT NOT NULL DEFAULT 'unknown',
    last_check_at TEXT,
    error_rate REAL NOT NULL DEFAULT 0,
    inflight INTEGER NOT NULL DEFAULT 0,
    has_key INTEGER NOT NULL DEFAULT 0,
    key_hint TEXT,
    circuit_open_until TEXT,
    failure_count INTEGER NOT NULL DEFAULT 0,
    credential_fingerprint TEXT,
    config_revision TEXT,
    last_error_code TEXT
);

CREATE TABLE IF NOT EXISTS provider_order_undo (
    token TEXT PRIMARY KEY,
    previous_order TEXT NOT NULL,
    expires_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS access_grants (
    id TEXT PRIMARY KEY,
    bot_id TEXT,
    subject TEXT NOT NULL,
    scope TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'active',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS bot_quotas (
    owner_id TEXT NOT NULL,
    platform TEXT NOT NULL CHECK (platform IN ('zalo', 'messenger', 'whatsapp')),
    allowed INTEGER NOT NULL DEFAULT 0,
    expires_at TEXT,
    granted_by TEXT,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (owner_id, platform)
);

CREATE INDEX IF NOT EXISTS idx_bot_quotas_owner ON bot_quotas (owner_id);

CREATE TABLE IF NOT EXISTS bot_limits (
    owner_id TEXT PRIMARY KEY,
    allowed INTEGER NOT NULL DEFAULT 0,
    expires_at TEXT,
    granted_by TEXT,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS events (
    id TEXT PRIMARY KEY,
    bot_id TEXT,
    type TEXT NOT NULL,
    severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'error', 'critical')),
    description TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS realtime_events (
    seq INTEGER PRIMARY KEY,
    event_id TEXT NOT NULL UNIQUE,
    bot_id TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL,
    severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'error', 'critical')),
    data_json TEXT NOT NULL,
    created_at_ms INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_realtime_events_created
    ON realtime_events (created_at_ms, seq);

CREATE INDEX IF NOT EXISTS idx_realtime_events_bot
    ON realtime_events (bot_id, seq);

CREATE TABLE IF NOT EXISTS instance_locks (
    instance_id TEXT PRIMARY KEY,
    owner_pid INTEGER NOT NULL,
    acquired_at TEXT NOT NULL,
    heartbeat_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS bot_products (
    id          TEXT PRIMARY KEY,
    bot_id      TEXT NOT NULL,
    name        TEXT NOT NULL,
    code        TEXT,
    kind        TEXT NOT NULL DEFAULT 'tour',
    description TEXT NOT NULL DEFAULT '',
    prices_json TEXT NOT NULL DEFAULT '[]',
    images_json TEXT NOT NULL DEFAULT '[]',
    addons_json TEXT NOT NULL DEFAULT '[]',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots(id)
);

CREATE INDEX IF NOT EXISTS idx_bot_products_bot ON bot_products(bot_id);
CREATE INDEX IF NOT EXISTS idx_bot_products_bot_sort ON bot_products(bot_id, sort_order);

-- Operator quick messages ("kịch bản") available from every chat of one account.
CREATE TABLE IF NOT EXISTS scenarios (
    id          TEXT PRIMARY KEY,
    owner_id    TEXT NOT NULL,
    title       TEXT NOT NULL,
    body        TEXT NOT NULL,
    keywords    TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_scenarios_owner ON scenarios(owner_id, sort_order, updated_at);

-- The sender polls pending rows by status and the inbox lists by conversation;
-- without these every send/list did a full table scan.
CREATE INDEX IF NOT EXISTS idx_messages_send_status ON messages(send_status);
CREATE INDEX IF NOT EXISTS idx_messages_conversation_created ON messages(conversation_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_messages_platform_id ON messages(platform_message_id);
CREATE INDEX IF NOT EXISTS idx_events_created_at ON events(created_at);
CREATE INDEX IF NOT EXISTS idx_conversations_bot_attention ON conversations(bot_id, state, last_message_at);

CREATE TABLE IF NOT EXISTS bot_feature_state (
    bot_id        TEXT NOT NULL,
    contact_id    TEXT NOT NULL,
    feature_code  TEXT NOT NULL,
    counter       INTEGER NOT NULL DEFAULT 0,
    window_start  TEXT NOT NULL,
    last_event_at TEXT NOT NULL,
    blocked_until TEXT,
    note          TEXT,
    PRIMARY KEY (bot_id, contact_id, feature_code),
    FOREIGN KEY (bot_id) REFERENCES bots(id)
);

CREATE INDEX IF NOT EXISTS idx_feature_state_block
    ON bot_feature_state (bot_id, feature_code, blocked_until);

CREATE TABLE IF NOT EXISTS conversation_summary (
    conversation_id TEXT PRIMARY KEY,
    summary         TEXT NOT NULL DEFAULT '',
    summarized_upto TEXT,
    updated_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS conversation_language (
    conversation_id TEXT PRIMARY KEY,
    language        TEXT NOT NULL DEFAULT '',
    updated_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS conversation_labels (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    label           TEXT NOT NULL,
    source          TEXT NOT NULL DEFAULT 'ai',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    FOREIGN KEY (conversation_id) REFERENCES conversations(id)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_conversation_labels_unique
    ON conversation_labels (conversation_id, label);

CREATE TABLE IF NOT EXISTS go_schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS outbox (
    id TEXT PRIMARY KEY,
    topic TEXT NOT NULL,
    dedupe_key TEXT NOT NULL UNIQUE,
    payload_json TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending',
    visible_at TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    lease_until TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_outbox_ready ON outbox (state, visible_at);

CREATE TABLE IF NOT EXISTS plugin_runs (
    run_key TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL DEFAULT '',
    source_key TEXT NOT NULL,
    plugin TEXT NOT NULL,
    binding_id TEXT NOT NULL,
    hook TEXT NOT NULL,
    config_version INTEGER NOT NULL DEFAULT 0,
    config_revision INTEGER NOT NULL DEFAULT 0,
    plan_hash TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'claimed'
        CHECK (status IN ('claimed', 'succeeded', 'failed', 'skipped', 'blocked', 'retry_scheduled', 'disabled')),
    result_json TEXT NOT NULL DEFAULT '{}',
    error_code TEXT,
    attempt INTEGER NOT NULL DEFAULT 1,
    lease_token TEXT,
    fence INTEGER NOT NULL DEFAULT 0,
    lease_until_ms INTEGER,
    started_at_ms INTEGER NOT NULL,
    finished_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_plugin_runs_bot_time ON plugin_runs(bot_id, created_at_ms);
CREATE INDEX IF NOT EXISTS idx_plugin_runs_status_time ON plugin_runs(status, created_at_ms);

-- Timer slots give at-least-once tick semantics one logical claim per
-- (bot, kind, scheduled_key). A lease only serialises concurrent ticks; the
-- action ledger/plan remains the authority for the side effect.
CREATE TABLE IF NOT EXISTS timer_slots (
    bot_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    scheduled_key TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'claimed', 'succeeded', 'failed')),
    lease_token TEXT,
    lease_until_ms INTEGER NOT NULL DEFAULT 0,
    watermark TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (bot_id, kind, scheduled_key)
);

CREATE INDEX IF NOT EXISTS idx_timer_slots_due ON timer_slots(status, lease_until_ms);

CREATE TABLE IF NOT EXISTS reply_plans (
    plan_id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    source_generation INTEGER NOT NULL,
    plan_kind TEXT NOT NULL,
    consumed_ids_json TEXT NOT NULL DEFAULT '[]',
    frozen_parts_json TEXT NOT NULL DEFAULT '[]',
    config_revision TEXT NOT NULL DEFAULT '',
    plan_hash TEXT NOT NULL,
    created_at_ms INTEGER NOT NULL,
    UNIQUE (bot_id, conversation_id, source_generation, plan_kind)
);

CREATE TABLE IF NOT EXISTS outbound_actions (
    action_key TEXT PRIMARY KEY,
    message_id TEXT NOT NULL,
    bot_id TEXT NOT NULL DEFAULT '',
    conversation_id TEXT NOT NULL DEFAULT '',
    part_index INTEGER NOT NULL DEFAULT 0,
    action_type TEXT NOT NULL DEFAULT 'send',
    status TEXT NOT NULL DEFAULT 'prepared'
        CHECK (status IN ('prepared', 'started', 'succeeded', 'failed', 'unknown', 'canceled')),
    request_hash TEXT NOT NULL DEFAULT '',
    start_token TEXT,
    fence INTEGER NOT NULL DEFAULT 0,
    attempt INTEGER NOT NULL DEFAULT 0,
    platform_message_id TEXT,
    receipt_json TEXT,
    attempts_json TEXT NOT NULL DEFAULT '[]',
    started_at_ms INTEGER,
    finished_at_ms INTEGER,
    next_at_ms INTEGER,
    error_code TEXT,
    error_message TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (message_id, part_index, action_type)
);

CREATE INDEX IF NOT EXISTS idx_outbound_actions_due
    ON outbound_actions (status, next_at_ms);

CREATE TABLE IF NOT EXISTS plugin_state (
    bot_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL DEFAULT '',
    plugin TEXT NOT NULL,
    key TEXT NOT NULL,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (bot_id, conversation_id, plugin, key)
);

CREATE TABLE IF NOT EXISTS platform_accounts (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    platform TEXT NOT NULL,
    external_id TEXT NOT NULL,
    display_name TEXT,
    session_state TEXT NOT NULL DEFAULT 'disconnected',
    session_updated_at TEXT,
    UNIQUE (bot_id, external_id)
);

-- One active platform identity (Zalo user id, WhatsApp phone/JID or Messenger
-- page id) may belong to exactly one bot. The row survives logout/unlink; it is
-- released when the admin deletes the bot or explicitly changes the account.
CREATE TABLE IF NOT EXISTS platform_identities (
    id TEXT PRIMARY KEY,
    platform TEXT NOT NULL,
    identity_key TEXT NOT NULL,
    bot_id TEXT NOT NULL,
    owner_id TEXT,
    display_name TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL DEFAULT 'active'
        CHECK (state IN ('active', 'released')),
    bound_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    released_at TEXT,
    released_by TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_platform_identities_active
    ON platform_identities (platform, identity_key)
    WHERE state = 'active';

CREATE INDEX IF NOT EXISTS idx_platform_identities_bot
    ON platform_identities (bot_id, state);

CREATE TABLE IF NOT EXISTS auth_sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    device_id TEXT NOT NULL,
    device_key_hash TEXT NOT NULL,
    session_version INTEGER NOT NULL DEFAULT 1,
    device_label TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    ip TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked_at TEXT,
    revoke_reason TEXT NOT NULL DEFAULT '',
    risk_count INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_auth_sessions_user_active
    ON auth_sessions (user_id, revoked_at, expires_at, created_at);

-- Billing / license. One account per user; token ledger is append-only.
CREATE TABLE IF NOT EXISTS billing_accounts (
    user_id TEXT PRIMARY KEY,
    plan TEXT NOT NULL DEFAULT 'free',
    plan_status TEXT NOT NULL DEFAULT 'active',
    plan_started_at TEXT,
    plan_expires_at TEXT,
    free_tokens REAL NOT NULL DEFAULT 50,
    free_reset_at TEXT NOT NULL,
    free_week_reset_at TEXT NOT NULL DEFAULT '',
    paid_tokens REAL NOT NULL DEFAULT 0,
    catalog_tier TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS billing_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    kind TEXT NOT NULL DEFAULT 'tokens',
    units INTEGER NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    expires_at TEXT,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_billing_grants_user
    ON billing_grants (user_id, created_at);

CREATE TABLE IF NOT EXISTS token_ledger (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    delta REAL NOT NULL,
    balance_after REAL NOT NULL,
    reason TEXT NOT NULL,
    source_key TEXT UNIQUE,
    note TEXT NOT NULL DEFAULT '',
    actor_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_token_ledger_user
    ON token_ledger (user_id, created_at);

-- Extra bot slots bought with paid tokens. Each row is additive and expires
-- independently so a later purchase never overwrites an admin bot limit.
CREATE TABLE IF NOT EXISTS bot_slots (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    quantity INTEGER NOT NULL,
    expires_at TEXT NOT NULL,
    source_key TEXT UNIQUE,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_slots_user
    ON bot_slots (user_id, expires_at);

-- Admin-editable token prices. Missing codes use the defaults in
-- internal/features/pricing.go; a row here is an explicit override.
CREATE TABLE IF NOT EXISTS token_prices (
    code TEXT PRIMARY KEY,
    price REAL NOT NULL,
    updated_at TEXT NOT NULL
);

-- One row per (owner, platform, contact). slot_state is active/locked/archived.
CREATE TABLE IF NOT EXISTS billing_customers (
    owner_id TEXT NOT NULL,
    platform TEXT NOT NULL,
    contact_id TEXT NOT NULL,
    slot_state TEXT NOT NULL DEFAULT 'active',
    last_activity_at TEXT NOT NULL,
    locked_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (owner_id, platform, contact_id)
);

CREATE INDEX IF NOT EXISTS idx_billing_customers_active
    ON billing_customers (owner_id, slot_state, last_activity_at);

-- Operator-managed labels. Each owner gets a generic starter set on first use
-- and can create, rename or delete labels afterwards. order_completed is the
-- one locked row because purchased_at and the "đã mua" table depend on it.
CREATE TABLE IF NOT EXISTS customer_labels (
    owner_id   TEXT NOT NULL,
    code       TEXT NOT NULL,
    name       TEXT NOT NULL,
    locked     INTEGER NOT NULL DEFAULT 0,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (owner_id, code)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_customer_labels_name
    ON customer_labels (owner_id, name COLLATE NOCASE);

-- CRM fields entered by the operator. Contact id/platform remain the routing
-- key; this table is only descriptive data.
CREATE TABLE IF NOT EXISTS contact_profiles (
    owner_id     TEXT NOT NULL,
    platform     TEXT NOT NULL,
    contact_id   TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    phone        TEXT NOT NULL DEFAULT '',
    email        TEXT NOT NULL DEFAULT '',
    gender       TEXT NOT NULL DEFAULT '',
    age          INTEGER,
    avatar       TEXT NOT NULL DEFAULT '',
    address      TEXT NOT NULL DEFAULT '',
    country      TEXT NOT NULL DEFAULT '',
    notes        TEXT NOT NULL DEFAULT '',
    tags_json    TEXT NOT NULL DEFAULT '[]',
    purchased_at TEXT,
    gender_checked_at TEXT,
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (owner_id, platform, contact_id)
);

-- idx_contact_profiles_purchased is created in migrate() after ensureColumns,
-- because existing databases add purchased_at with ALTER TABLE.

-- One batch is the set of customers the operator scheduled in one action. The
-- 5-message cap is per batch: after five sends the batch pauses so the operator
-- can change the wording before continuing.
CREATE TABLE IF NOT EXISTS booking_batches (
    id              TEXT PRIMARY KEY,
    owner_id        TEXT NOT NULL,
    message_mode    TEXT NOT NULL DEFAULT 'manual'
        CHECK (message_mode IN ('manual', 'ai', 'scenario')),
    message_template TEXT NOT NULL DEFAULT '',
    scenario_id     TEXT,
    ai_instruction  TEXT,
    status          TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'paused', 'completed', 'cancelled')),
    sent_count      INTEGER NOT NULL DEFAULT 0,
    cap             INTEGER NOT NULL DEFAULT 5,
    pause_reason    TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_booking_batches_owner
    ON booking_batches (owner_id, status, created_at);

CREATE TABLE IF NOT EXISTS customer_bookings (
    id              TEXT PRIMARY KEY,
    batch_id        TEXT NOT NULL,
    owner_id        TEXT NOT NULL,
    bot_id          TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    platform        TEXT NOT NULL,
    contact_id      TEXT NOT NULL,
    contact_name    TEXT NOT NULL DEFAULT '',
    scheduled_date  TEXT NOT NULL,
    scheduled_at    TEXT NOT NULL,
    message_text    TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'cancelled')),
    error           TEXT,
    attempts        INTEGER NOT NULL DEFAULT 0,
    sent_at         TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    FOREIGN KEY (batch_id) REFERENCES booking_batches(id),
    UNIQUE (batch_id, conversation_id)
);

CREATE INDEX IF NOT EXISTS idx_customer_bookings_due
    ON customer_bookings (status, scheduled_at);
CREATE INDEX IF NOT EXISTS idx_customer_bookings_owner_date
    ON customer_bookings (owner_id, scheduled_date, scheduled_at);
CREATE INDEX IF NOT EXISTS idx_customer_bookings_batch
    ON customer_bookings (batch_id, status);

CREATE TABLE IF NOT EXISTS reply_suggestions (
    conversation_id   TEXT NOT NULL,
    source_message_id TEXT NOT NULL,
    suggestions_json  TEXT NOT NULL DEFAULT '[]',
    provider          TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    PRIMARY KEY (conversation_id, source_message_id)
);

CREATE INDEX IF NOT EXISTS idx_reply_suggestions_conversation
    ON reply_suggestions (conversation_id, created_at);

CREATE TABLE IF NOT EXISTS api_keys (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    prefix TEXT NOT NULL DEFAULT '',
    key_hash TEXT NOT NULL UNIQUE,
    scopes TEXT NOT NULL DEFAULT 'read',
    rate_limit_per_min INTEGER NOT NULL DEFAULT 60,
    last_used_at TEXT,
    revoked_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_api_keys_user
    ON api_keys (user_id, revoked_at, created_at);

CREATE TABLE IF NOT EXISTS announcements (
    id                TEXT PRIMARY KEY,
    title             TEXT NOT NULL DEFAULT '',
    body              TEXT NOT NULL DEFAULT '',
    image_ref         TEXT NOT NULL DEFAULT '',
    image_preview_ref TEXT NOT NULL DEFAULT '',
    enabled           INTEGER NOT NULL DEFAULT 0,
    repeat_daily      INTEGER NOT NULL DEFAULT 0,
    kind              TEXT NOT NULL DEFAULT 'banner',
    expires_at        TEXT NOT NULL DEFAULT '',
    created_by        TEXT,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_announcements_active
    ON announcements (enabled, expires_at);

CREATE TABLE IF NOT EXISTS announcement_token_pools (
    announcement_id TEXT PRIMARY KEY,
    mode            TEXT NOT NULL DEFAULT 'pool',
    total_tokens    INTEGER NOT NULL,
    per_user        INTEGER NOT NULL,
    max_claimants   INTEGER NOT NULL,
    claimed_tokens  INTEGER NOT NULL DEFAULT 0,
    claimed_count   INTEGER NOT NULL DEFAULT 0,
    expires_at      TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS announcement_token_claims (
    id              TEXT PRIMARY KEY,
    announcement_id TEXT NOT NULL,
    user_id         TEXT NOT NULL,
    amount          INTEGER NOT NULL,
    created_at      TEXT NOT NULL,
    UNIQUE (announcement_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_announcement_token_claims_user
    ON announcement_token_claims (user_id, created_at);

CREATE TABLE IF NOT EXISTS payment_requests (
    id           TEXT PRIMARY KEY,
    code         TEXT NOT NULL DEFAULT '',
    user_id      TEXT NOT NULL,
    username     TEXT NOT NULL DEFAULT '',
    display_name TEXT NOT NULL DEFAULT '',
    tokens       INTEGER NOT NULL DEFAULT 0,
    amount_vnd   INTEGER NOT NULL DEFAULT 0,
    amount_usd   REAL NOT NULL DEFAULT 0,
    method       TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'pending'
                 CHECK (status IN ('pending', 'approved', 'rejected')),
    created_at   TEXT NOT NULL,
    reviewed_at  TEXT NOT NULL DEFAULT '',
    reviewed_by  TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_payment_requests_status
    ON payment_requests (status, created_at);

CREATE INDEX IF NOT EXISTS idx_payment_requests_user
    ON payment_requests (user_id, created_at);

CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_requests_pending_user
    ON payment_requests (user_id) WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS inbound_spam_state (
    bot_id                 TEXT NOT NULL,
    contact_id             TEXT NOT NULL,
    window_start           TEXT NOT NULL DEFAULT '',
    window_count           INTEGER NOT NULL DEFAULT 0,
    last_message_at        TEXT NOT NULL DEFAULT '',
    last_text_hash         TEXT NOT NULL DEFAULT '',
    last_text              TEXT NOT NULL DEFAULT '',
    duplicate_window_start TEXT NOT NULL DEFAULT '',
    duplicate_count        INTEGER NOT NULL DEFAULT 0,
    gibberish_window_start TEXT NOT NULL DEFAULT '',
    gibberish_count        INTEGER NOT NULL DEFAULT 0,
    strike_count           INTEGER NOT NULL DEFAULT 0,
    blocked_until          TEXT NOT NULL DEFAULT '',
    permanent              INTEGER NOT NULL DEFAULT 0,
    block_reason           TEXT NOT NULL DEFAULT '',
    blocked_at             TEXT NOT NULL DEFAULT '',
    last_unblocked_at      TEXT NOT NULL DEFAULT '',
    updated_at             TEXT NOT NULL,
    PRIMARY KEY (bot_id, contact_id),
    FOREIGN KEY (bot_id) REFERENCES bots(id)
);

CREATE INDEX IF NOT EXISTS idx_inbound_spam_block
    ON inbound_spam_state (bot_id, blocked_until, permanent);

CREATE TABLE IF NOT EXISTS manual_send_guards (
    id                TEXT PRIMARY KEY,
    owner_id          TEXT NOT NULL,
    bot_id            TEXT NOT NULL,
    platform          TEXT NOT NULL DEFAULT '',
    contact_id        TEXT NOT NULL,
    contact_name      TEXT NOT NULL DEFAULT '',
    strikes           INTEGER NOT NULL DEFAULT 0,
    window_started_at TEXT NOT NULL DEFAULT '',
    window_count      INTEGER NOT NULL DEFAULT 0,
    last_sent_at      TEXT NOT NULL DEFAULT '',
    last_violation_at TEXT NOT NULL DEFAULT '',
    paused_until      TEXT NOT NULL DEFAULT '',
    locked_at         TEXT NOT NULL DEFAULT '',
    lock_reason       TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    UNIQUE (bot_id, contact_id),
    FOREIGN KEY (bot_id) REFERENCES bots(id)
);

CREATE INDEX IF NOT EXISTS idx_manual_send_guards_owner
    ON manual_send_guards (owner_id, locked_at, paused_until);

CREATE INDEX IF NOT EXISTS idx_manual_send_guards_bot_contact
    ON manual_send_guards (bot_id, contact_id);
`

// messageColumns, providerColumns, botColumns, conversationColumns and
// productColumns are the additive migrations introduced after the first
// schema. Each entry is applied only when the column is missing.
var messageColumns = [][2]string{
	{"provider_attempts", "TEXT"},
	{"reply_to_message_id", "TEXT"},
	{"quoted_message_id", "TEXT"},
	{"client_token", "TEXT"},
	{"latency_ms", "INTEGER"},
	{"attempt", "INTEGER NOT NULL DEFAULT 1"},
	{"updated_at", "TEXT"},
	{"media_preview_ref", "TEXT"},
	{"send_lease_until", "TEXT"},
	{"parts_json", "TEXT"},
	{"media_status", "TEXT NOT NULL DEFAULT 'none'"},
	{"media_source", "TEXT"},
	{"sender_external_id", "TEXT"},
	{"sender_name", "TEXT"},
	{"sender_avatar", "TEXT"},
	{"media_meta_json", "TEXT"},
	{"media_width", "INTEGER"},
	{"media_height", "INTEGER"},
	{"hidden_at", "TEXT"},
	{"revoked_at", "TEXT"},
	{"reaction_emoji", "TEXT"},
	{"translated_text", "TEXT"},
	{"translated_lang", "TEXT"},
	{"translated_at", "TEXT"},
	{"translation_visible", "INTEGER NOT NULL DEFAULT 0"},
}

var providerColumns = [][2]string{
	{"builtin", "INTEGER NOT NULL DEFAULT 0"},
	{"circuit_open_until", "TEXT"},
	{"failure_count", "INTEGER NOT NULL DEFAULT 0"},
	{"credential_fingerprint", "TEXT"},
	{"config_revision", "TEXT"},
	{"last_error_code", "TEXT"},
}

var botColumns = [][2]string{{"ai_enabled", "INTEGER NOT NULL DEFAULT 0"},
	{"login_mode", "TEXT NOT NULL DEFAULT 'qr'"},
	{"block_mode", "TEXT NOT NULL DEFAULT 'none'"},
	{"block_limit", "INTEGER NOT NULL DEFAULT 0"},
	{"startup_progress", "INTEGER NOT NULL DEFAULT 0"},
	{"startup_stage", "TEXT"},
	{"expires_at", "TEXT NOT NULL DEFAULT ''"},
	{"login_failures", "INTEGER NOT NULL DEFAULT 0"},
	{"persona", "TEXT NOT NULL DEFAULT ''"},
	{"knowledge", "TEXT NOT NULL DEFAULT ''"},
	{"service_prices_json", "TEXT NOT NULL DEFAULT '[]'"},
	{"plugins_json", "TEXT NOT NULL DEFAULT '{}'"},
	{"plugins_revision", "INTEGER NOT NULL DEFAULT 0"},
	{"feature_flags_json", "TEXT NOT NULL DEFAULT '{}'"},
	{"owner_id", "TEXT REFERENCES users(id)"},
	{"deleted_at", "TEXT"},
	{"ai_suite_enabled", "INTEGER NOT NULL DEFAULT 0"},
	{"active_config_id", "TEXT"},
	{"identity_conflict_json", "TEXT NOT NULL DEFAULT ''"},
	{"proxy_id", "TEXT NOT NULL DEFAULT ''"},
	{"login_proxy_id", "TEXT NOT NULL DEFAULT ''"},
}

var proxyColumns = [][2]string{
	{"last_error", "TEXT NOT NULL DEFAULT ''"},
}

var userColumns = [][2]string{
	{"failed_attempts", "INTEGER NOT NULL DEFAULT 0"},
	{"lock_level", "INTEGER NOT NULL DEFAULT 0"},
	{"lock_count", "INTEGER NOT NULL DEFAULT 0"},
	{"locked_until", "TEXT NOT NULL DEFAULT ''"},
	{"last_failed_at", "TEXT NOT NULL DEFAULT ''"},
	{"click_violations", "INTEGER NOT NULL DEFAULT 0"},
	{"click_blocked", "INTEGER NOT NULL DEFAULT 0"},
	{"click_blocked_at", "TEXT NOT NULL DEFAULT ''"},
	{"click_block_reason", "TEXT NOT NULL DEFAULT ''"},
	{"click_last_action", "TEXT NOT NULL DEFAULT ''"},
	{"click_last_at", "TEXT NOT NULL DEFAULT ''"},
	{"must_change_password", "INTEGER NOT NULL DEFAULT 0"},
	{"password_changed_at", "TEXT"},
	{"deleted_at", "TEXT"},
	{"deleted_by", "TEXT"},
	{"parent_id", "TEXT"},
	{"sub_state", "TEXT NOT NULL DEFAULT ''"},
	{"sub_expires_at", "TEXT"},
	{"permissions_json", "TEXT"},
	{"sub_limit", "INTEGER NOT NULL DEFAULT 0"},
	{"email", "TEXT NOT NULL DEFAULT ''"},
	{"email_verified", "INTEGER NOT NULL DEFAULT 0"},
}

var accessGrantColumns = [][2]string{
	{"subject_user_id", "TEXT"},
	{"expires_at", "TEXT"},
	{"granted_at", "TEXT"},
	{"granted_by", "TEXT"},
	{"revoked_at", "TEXT"},
}

var authSessionColumns = [][2]string{
	{"session_version", "INTEGER NOT NULL DEFAULT 1"},
}

var conversationColumns = [][2]string{
	{"contact_avatar", "TEXT"},
	{"ai_blocked", "INTEGER NOT NULL DEFAULT 0"},
	{"chat_blocked", "INTEGER NOT NULL DEFAULT 0"},
	{"insight_enabled", "INTEGER NOT NULL DEFAULT 0"},
	{"label_enabled", "INTEGER NOT NULL DEFAULT 0"},
	{"insight_json", "TEXT"},
	{"thread_type", "TEXT NOT NULL DEFAULT ''"},
	{"last_inbound_at", "TEXT"},
	{"window_expires_at", "TEXT"},
	{"ai_generation", "INTEGER NOT NULL DEFAULT 0"},
	{"coalesce_deadline", "TEXT"},
}

var productColumns = [][2]string{
	{"images_json", "TEXT NOT NULL DEFAULT '[]'"},
	{"addons_json", "TEXT NOT NULL DEFAULT '[]'"},
}

var contactProfileColumns = [][2]string{
	{"purchased_at", "TEXT"},
	{"gender_checked_at", "TEXT"},
	{"country", "TEXT NOT NULL DEFAULT ''"},
}

var customerBookingColumns = [][2]string{
	{"contact_name", "TEXT NOT NULL DEFAULT ''"},
}

var announcementColumns = [][2]string{
	{"repeat_daily", "INTEGER NOT NULL DEFAULT 0"},
	{"kind", "TEXT NOT NULL DEFAULT 'banner'"},
}

var announcementTokenPoolColumns = [][2]string{
	{"mode", "TEXT NOT NULL DEFAULT 'pool'"},
}

var billingAccountColumns = [][2]string{
	{"catalog_tier", "TEXT NOT NULL DEFAULT ''"},
	{"free_week_reset_at", "TEXT NOT NULL DEFAULT ''"},
}

var spamStateColumns = [][2]string{
	{"gibberish_window_start", "TEXT NOT NULL DEFAULT ''"},
	{"gibberish_count", "INTEGER NOT NULL DEFAULT 0"},
}

var paymentRequestColumns = [][2]string{
	{"code", "TEXT NOT NULL DEFAULT ''"},
}

var paymentSettingsColumns = [][2]string{
	{"paypal_name", "TEXT NOT NULL DEFAULT ''"},
	{"momo_number", "TEXT NOT NULL DEFAULT ''"},
	{"momo_name", "TEXT NOT NULL DEFAULT ''"},
	{"usdt_network", "TEXT NOT NULL DEFAULT ''"},
	{"usdt_address", "TEXT NOT NULL DEFAULT ''"},
	{"usdt_name", "TEXT NOT NULL DEFAULT ''"},
	{"binance_pay_uid", "TEXT NOT NULL DEFAULT ''"},
	{"binance_pay_name", "TEXT NOT NULL DEFAULT ''"},
}
