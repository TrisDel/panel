-- The household role looks at the main pages (1.171.0; design/appliances.md,
-- decisions 304-306): Home, Network, NAS, Self-hosted, Activity's Recent
-- and Status, read only. Each module's <id>.access opens its page and what it
-- reads; what it changes needs the module's own write permission, which the
-- role does not have. Not Accounts, the logs, the audit trail, VPN or
-- Maintenance.
--
-- Activity's Recent has a permission of its own, core.activity.read, so it
-- can be given without the audit trail: every role that could read the audit
-- trail -- and so Recent -- is given it, so nobody loses the page.

UPDATE roles SET description = 'The household page first, and the main pages to look at: is everything working, who is at home, and a few safe buttons.'
WHERE name = 'household' AND builtin = 1;

INSERT OR IGNORE INTO role_grants (role_id, pattern)
SELECT id, p FROM roles, (
    SELECT 'core.module.read' AS p UNION ALL
    SELECT 'core.activity.read'    UNION ALL
    SELECT 'net.access'            UNION ALL
    SELECT 'nas.access'            UNION ALL
    SELECT 'apps.access'           UNION ALL
    SELECT 'sys.access'            UNION ALL
    SELECT 'containers.access'
) WHERE roles.name = 'household';

INSERT OR IGNORE INTO role_grants (role_id, pattern)
SELECT DISTINCT role_id, 'core.activity.read' FROM role_grants WHERE pattern = 'core.audit.read';
