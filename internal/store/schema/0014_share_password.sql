-- The share password (1.116.0; design/appliances.md, decisions 101, 106):
-- the NT hash of the account's password, which SMB signs in with. Set
-- with the password, and filled in at the next sign-in for an account
-- whose password was set before; '' until then, and whenever the password
-- changes without it (a restore from an older backup, a change from a
-- panel that does not know it). It travels with shared accounts.
ALTER TABLE users ADD COLUMN nt_hash TEXT NOT NULL DEFAULT '';
