-- CreateTable
CREATE TABLE "DiscordNotificationTarget" (
    "id" UUID NOT NULL,
    "organizationId" UUID NOT NULL,
    "guildId" TEXT NOT NULL,
    "guildName" TEXT NOT NULL,
    "channelId" TEXT NOT NULL,
    "channelName" TEXT NOT NULL,
    "connectedDiscordUserId" TEXT,
    "connectedDiscordUsername" TEXT,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL,

    CONSTRAINT "DiscordNotificationTarget_pkey" PRIMARY KEY ("id")
);

-- CreateIndex
CREATE UNIQUE INDEX "DiscordNotificationTarget_organizationId_key" ON "DiscordNotificationTarget"("organizationId");

-- CreateIndex
CREATE INDEX "DiscordNotificationTarget_guildId_idx" ON "DiscordNotificationTarget"("guildId");

-- CreateIndex
CREATE INDEX "DiscordNotificationTarget_channelId_idx" ON "DiscordNotificationTarget"("channelId");

-- AddForeignKey
ALTER TABLE "DiscordNotificationTarget"
ADD CONSTRAINT "DiscordNotificationTarget_organizationId_fkey"
FOREIGN KEY ("organizationId") REFERENCES "Organization"("id") ON DELETE CASCADE ON UPDATE CASCADE;
