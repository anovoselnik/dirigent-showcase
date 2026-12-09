-- AlterEnum
ALTER TYPE "ApiKeyKind" ADD VALUE 'PROJECT';

-- AlterTable
ALTER TABLE "Project"
ADD COLUMN "projectNumber" INTEGER,
ADD COLUMN "projectColumnName" TEXT;

-- AlterTable
ALTER TABLE "ApiKey"
ADD COLUMN "projectId" UUID;

-- CreateIndex
CREATE INDEX "ApiKey_projectId_idx" ON "ApiKey"("projectId");

-- AddForeignKey
ALTER TABLE "ApiKey"
ADD CONSTRAINT "ApiKey_projectId_fkey" FOREIGN KEY ("projectId") REFERENCES "Project"("id") ON DELETE SET NULL ON UPDATE CASCADE;
