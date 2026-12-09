-- CreateEnum
CREATE TYPE "DiscordFeedbackDeliveryStatus" AS ENUM ('PENDING', 'DELIVERED');

-- CreateTable
CREATE TABLE "DiscordPullRequestThread" (
    "id" UUID NOT NULL,
    "organizationId" UUID NOT NULL,
    "projectId" UUID NOT NULL,
    "pullRequestNumber" INTEGER NOT NULL,
    "channelId" TEXT NOT NULL,
    "reviewReadyMessageId" TEXT NOT NULL,
    "threadChannelId" TEXT,
    "lastHeadRefOid" TEXT NOT NULL,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL,

    CONSTRAINT "DiscordPullRequestThread_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "DiscordFeedbackAddressedEvent" (
    "id" UUID NOT NULL,
    "organizationId" UUID NOT NULL,
    "projectId" UUID NOT NULL,
    "pullRequestNumber" INTEGER NOT NULL,
    "headRefOid" TEXT NOT NULL,
    "commentId" TEXT NOT NULL,
    "commentUrl" TEXT NOT NULL,
    "commentKind" TEXT NOT NULL,
    "commentAuthorLogin" TEXT,
    "commentSnippet" TEXT,
    "status" "DiscordFeedbackDeliveryStatus" NOT NULL DEFAULT 'PENDING',
    "deliveredAt" TIMESTAMP(3),
    "discordMessageId" TEXT,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL,

    CONSTRAINT "DiscordFeedbackAddressedEvent_pkey" PRIMARY KEY ("id")
);

-- CreateIndex
CREATE UNIQUE INDEX "DiscordPullRequestThread_projectId_pullRequestNumber_key" ON "DiscordPullRequestThread"("projectId", "pullRequestNumber");

-- CreateIndex
CREATE INDEX "DiscordPullRequestThread_organizationId_projectId_idx" ON "DiscordPullRequestThread"("organizationId", "projectId");

-- CreateIndex
CREATE UNIQUE INDEX "DiscordFeedbackAddressedEvent_projectId_pullRequestNumber_headRefOid_commentId_key" ON "DiscordFeedbackAddressedEvent"("projectId", "pullRequestNumber", "headRefOid", "commentId");

-- CreateIndex
CREATE INDEX "DiscordFeedbackAddressedEvent_organizationId_projectId_pullRequestN_idx" ON "DiscordFeedbackAddressedEvent"("organizationId", "projectId", "pullRequestNumber");

-- CreateIndex
CREATE INDEX "DiscordFeedbackAddressedEvent_status_deliveredAt_idx" ON "DiscordFeedbackAddressedEvent"("status", "deliveredAt");

-- AddForeignKey
ALTER TABLE "DiscordPullRequestThread"
ADD CONSTRAINT "DiscordPullRequestThread_organizationId_fkey"
FOREIGN KEY ("organizationId") REFERENCES "Organization"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "DiscordPullRequestThread"
ADD CONSTRAINT "DiscordPullRequestThread_projectId_fkey"
FOREIGN KEY ("projectId") REFERENCES "Project"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "DiscordFeedbackAddressedEvent"
ADD CONSTRAINT "DiscordFeedbackAddressedEvent_organizationId_fkey"
FOREIGN KEY ("organizationId") REFERENCES "Organization"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "DiscordFeedbackAddressedEvent"
ADD CONSTRAINT "DiscordFeedbackAddressedEvent_projectId_fkey"
FOREIGN KEY ("projectId") REFERENCES "Project"("id") ON DELETE CASCADE ON UPDATE CASCADE;
