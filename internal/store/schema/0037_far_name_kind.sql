-- What a named far end is (1.230.0): "A game", "Video" ... so it shows in
-- that group ("Playing Rustoria", under Games). Empty: as panel guessed.
-- And a key may now be "site:" and a whole site: rustoria.uk for every
-- name under it.
ALTER TABLE far_names ADD COLUMN kind TEXT NOT NULL DEFAULT '';
