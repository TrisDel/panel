-- Reading the machine's logs.
--
-- Two permissions, not one. core.log.read covers the daemons and the kernel;
-- core.log.sensitive is needed as well for the logs that name people and their
-- failed sign-ins. Somebody who may watch what the daemons are doing is not
-- thereby somebody who may read who tried to get in, and on a machine with more
-- than one operator that distinction is worth being able to grant separately.
--
-- admin holds '**' and needs no entry here.
--
-- The operator runs the machine, so the daemon log is part of that job.
INSERT INTO role_grants (role_id, pattern)
SELECT id, 'core.log.read' FROM roles WHERE name = 'operator';

-- The auditor's whole purpose is reading the record of what happened, which is
-- the one role where the sign-in log is the point rather than an overreach.
INSERT INTO role_grants (role_id, pattern)
SELECT id, p FROM roles, (
    SELECT 'core.log.read' AS p UNION ALL
    SELECT 'core.log.sensitive'
) WHERE roles.name = 'auditor';
