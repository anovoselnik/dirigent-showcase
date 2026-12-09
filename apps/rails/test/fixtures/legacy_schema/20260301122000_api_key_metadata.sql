-- AlterTable
ALTER TABLE "ApiKey"
ADD COLUMN "createdByUserId" UUID,
ADD COLUMN "expiresAt" TIMESTAMP(3),
ADD COLUMN "lastUsedIp" TEXT,
ADD COLUMN "usageCount" BIGINT NOT NULL DEFAULT 0,
ADD COLUMN "revokedByUserId" UUID,
ADD COLUMN "revokeReason" TEXT;

-- CreateIndex
CREATE INDEX "ApiKey_keyPrefix_idx" ON "ApiKey"("keyPrefix");

-- CreateIndex
CREATE INDEX "ApiKey_projectId_revokedAt_idx" ON "ApiKey"("projectId", "revokedAt");

-- CreateIndex
CREATE INDEX "ApiKey_projectId_createdAt_idx" ON "ApiKey"("projectId", "createdAt");
