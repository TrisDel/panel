-- Who is a grown-up and who is a child (1.217.0; the operator, 30
-- November 2026: "you should know who is a parent and who is a kid").
-- '' until somebody says: then a person with a bedtime or a daily time is
-- taken for a child, anyone else for a grown-up, as before.
ALTER TABLE people ADD COLUMN role TEXT NOT NULL DEFAULT '';
