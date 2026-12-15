-- Share-only accounts (1.119.0; design/appliances.md, decisions 112, 116):
-- accounts that open the NAS's shares -- a TV, a scanner, a guest -- and
-- cannot sign in to the panel, so they have no panel password: only the NT
-- hash of their share password, which is what SMB signs in with. They
-- belong to this device and do not travel with shared accounts.
CREATE TABLE share_accounts (
    name       TEXT    PRIMARY KEY,
    note       TEXT    NOT NULL DEFAULT '',
    nt_hash    TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
