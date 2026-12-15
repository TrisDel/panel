-- What a far end is called here (1.156.0; design/appliances.md, decision
-- 268): "Yes, call it..." on a connection the panel did not recognise, for
-- every device. Keyed by what the panel knows it by: "name:" and the name a
-- device asked for it, or "addr:" and its address when none did.
CREATE TABLE far_names (
    key        TEXT    PRIMARY KEY,
    name       TEXT    NOT NULL,
    set_by     TEXT    NOT NULL DEFAULT '',
    set_at     INTEGER NOT NULL
);
