-- Media became Apps (1.109.0): a role that was granted media.access,
-- media.control or media.manage -- or media.* -- is granted the same of
-- Apps, whose permissions cover what Media's did. Moved, not copied: the
-- media permissions name nothing now.
UPDATE OR IGNORE role_grants SET pattern = 'apps.' || substr(pattern, 7) WHERE pattern LIKE 'media.%';
DELETE FROM role_grants WHERE pattern LIKE 'media.%';
