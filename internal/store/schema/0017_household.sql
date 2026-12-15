-- The household page (1.125.0; design/appliances.md, decisions 145-151).
--
-- People: who lives here, each with a colour, and optionally the panel
-- account that is them (by name, as accounts travel between panels by
-- name). Kept on this panel: its devices are this network's.
CREATE TABLE people (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    colour     TEXT    NOT NULL DEFAULT '',
    username   TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

-- Which person a device belongs to, by its hardware address. A device
-- nobody has assigned belongs to the house.
CREATE TABLE device_owner (
    mac       TEXT    PRIMARY KEY,
    person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE
);

-- Small facts the household page keeps between requests: until when ads
-- are let through, when the connection and the router were last
-- restarted, and by whom.
CREATE TABLE household_state (
    k TEXT PRIMARY KEY,
    v TEXT NOT NULL
);

-- The role: this one page, its four actions, and the live updates every
-- signed-in page listens to.
--
-- It may be here already (1.125.1): roles are shared between panels that
-- share accounts, so a panel still on 1.124.0 took 'household' from one
-- updated before it -- as a role of its own, not built in -- and this
-- insert then failed on the name, panel-api stopped at start, and the
-- operator's router did not come back from its update. So the role is
-- made built in whether or not it is here, and its grants added to
-- whatever it has.
INSERT INTO roles (name, description, builtin) VALUES
    ('household', 'The household page: is everything working, who is at home, and a few safe buttons.', 1)
ON CONFLICT(name) DO UPDATE SET builtin = 1;

INSERT OR IGNORE INTO role_grants (role_id, pattern)
SELECT id, p FROM roles, (
    SELECT 'core.household.read' AS p UNION ALL
    SELECT 'core.household.act'        UNION ALL
    SELECT 'core.event.subscribe'
) WHERE roles.name = 'household';
