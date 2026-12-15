CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT    NOT NULL UNIQUE,
    display_name  TEXT    NOT NULL DEFAULT '',
    pw_hash       TEXT    NOT NULL,
    totp_secret   TEXT    NOT NULL DEFAULT '',
    totp_enabled  INTEGER NOT NULL DEFAULT 0,
    disabled      INTEGER NOT NULL DEFAULT 0,
    failed_logins INTEGER NOT NULL DEFAULT 0,
    locked_until  INTEGER NOT NULL DEFAULT 0,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

CREATE TABLE roles (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    description TEXT    NOT NULL DEFAULT '',
    builtin     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE role_grants (
    role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    pattern TEXT    NOT NULL,
    PRIMARY KEY (role_id, pattern)
);

CREATE TABLE user_roles (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, role_id)
);

-- Sessions store only a fingerprint of the bearer token. A stolen database
-- backup must not be a stack of live sessions.
CREATE TABLE sessions (
    token_fp    TEXT    PRIMARY KEY,
    csrf_token  TEXT    NOT NULL,
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at  INTEGER NOT NULL,
    last_seen   INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    remote_addr TEXT    NOT NULL DEFAULT '',
    user_agent  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user   ON sessions(user_id);
CREATE INDEX sessions_expiry ON sessions(expires_at);

CREATE TABLE audit (
    id          INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,
    tier        TEXT    NOT NULL,
    actor       TEXT    NOT NULL DEFAULT '-',
    actor_id    INTEGER,
    action      TEXT    NOT NULL,
    target      TEXT    NOT NULL DEFAULT '',
    result      TEXT    NOT NULL,
    detail      TEXT    NOT NULL DEFAULT '',
    remote_addr TEXT    NOT NULL DEFAULT '',
    request_id  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX audit_ts     ON audit(ts DESC);
CREATE INDEX audit_actor  ON audit(actor, ts DESC);
CREATE INDEX audit_action ON audit(action, ts DESC);

-- The audit trail is append-only at the storage layer, not just by convention.
CREATE TRIGGER audit_immutable_update BEFORE UPDATE ON audit
BEGIN SELECT RAISE(ABORT, 'audit trail is append-only'); END;

CREATE TRIGGER audit_immutable_delete BEFORE DELETE ON audit
BEGIN SELECT RAISE(ABORT, 'audit trail is append-only'); END;

INSERT INTO roles (name, description, builtin) VALUES
    ('admin',    'Full control of the panel and every installed module.', 1),
    ('operator', 'Day-to-day service operation. No user or role changes.', 1),
    ('auditor',  'Read-only access to the audit trail and inventory.',     1);

INSERT INTO role_grants (role_id, pattern)
SELECT id, '**' FROM roles WHERE name = 'admin';

INSERT INTO role_grants (role_id, pattern)
SELECT id, p FROM roles, (
    SELECT 'core.system.read'    AS p UNION ALL
    SELECT 'core.module.read'          UNION ALL
    SELECT 'core.event.subscribe'      UNION ALL
    SELECT 'core.broker.ping'
) WHERE roles.name = 'operator';

INSERT INTO role_grants (role_id, pattern)
SELECT id, p FROM roles, (
    SELECT 'core.system.read'    AS p UNION ALL
    SELECT 'core.module.read'          UNION ALL
    SELECT 'core.audit.read'           UNION ALL
    SELECT 'core.event.subscribe'
) WHERE roles.name = 'auditor';
