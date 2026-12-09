-- Add project scope to Discord notification targets.
ALTER TABLE "DiscordNotificationTarget"
ADD COLUMN "projectId" UUID;

-- Attach each existing org-level target to the first project in that organization.
UPDATE "DiscordNotificationTarget" AS target
SET "projectId" = project_selection.id
FROM (
    SELECT DISTINCT ON ("organizationId")
        id,
        "organizationId"
    FROM "Project"
    ORDER BY "organizationId", "createdAt" ASC, id ASC
) AS project_selection
WHERE target."organizationId" = project_selection."organizationId";

-- Backfill all remaining projects from the legacy organization-level target.
INSERT INTO "DiscordNotificationTarget" (
    "id",
    "organizationId",
    "projectId",
    "guildId",
    "guildName",
    "channelId",
    "channelName",
    "connectedDiscordUserId",
    "connectedDiscordUsername",
    "createdAt",
    "updatedAt"
)
SELECT
    (
        substr(md5('discord-target:' || project.id::text), 1, 8) || '-' ||
        substr(md5('discord-target:' || project.id::text), 9, 4) || '-' ||
        substr(md5('discord-target:' || project.id::text), 13, 4) || '-' ||
        substr(md5('discord-target:' || project.id::text), 17, 4) || '-' ||
        substr(md5('discord-target:' || project.id::text), 21, 12)
    )::uuid,
    project."organizationId",
    project.id,
    source."guildId",
    source."guildName",
    source."channelId",
    source."channelName",
    source."connectedDiscordUserId",
    source."connectedDiscordUsername",
    CURRENT_TIMESTAMP,
    CURRENT_TIMESTAMP
FROM "Project" AS project
INNER JOIN "DiscordNotificationTarget" AS source
    ON source."organizationId" = project."organizationId"
LEFT JOIN "DiscordNotificationTarget" AS existing
    ON existing."projectId" = project.id
WHERE existing.id IS NULL;

-- Remove rows that cannot be attached to any project.
DELETE FROM "DiscordNotificationTarget"
WHERE "projectId" IS NULL;

-- Replace legacy uniqueness with project-level uniqueness.
DROP INDEX "DiscordNotificationTarget_organizationId_key";

ALTER TABLE "DiscordNotificationTarget"
ALTER COLUMN "projectId" SET NOT NULL;

CREATE UNIQUE INDEX "DiscordNotificationTarget_projectId_key" ON "DiscordNotificationTarget"("projectId");
CREATE INDEX "DiscordNotificationTarget_organizationId_idx" ON "DiscordNotificationTarget"("organizationId");

ALTER TABLE "DiscordNotificationTarget"
ADD CONSTRAINT "DiscordNotificationTarget_projectId_fkey"
FOREIGN KEY ("projectId") REFERENCES "Project"("id") ON DELETE CASCADE ON UPDATE CASCADE;
