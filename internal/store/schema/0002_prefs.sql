-- Per-user settings, scoped to the core or to one module.
--
-- In the database rather than the browser so a choice follows the person
-- between machines. The body is opaque JSON: the core stores and returns it
-- without looking inside, because what a module wants to remember is the
-- module's business.
CREATE TABLE user_prefs (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope      TEXT    NOT NULL,
    body       TEXT    NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, scope)
);
