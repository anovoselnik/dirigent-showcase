module LegacyImport
  class Record < ActiveRecord::Base
    self.abstract_class = true

    def readonly?
      true
    end
  end

  class OrganizationRecord < Record
    self.table_name = "Organization"
  end

  class UserRecord < Record
    self.table_name = "User"
  end

  class IntegrationConnectionRecord < Record
    self.table_name = "IntegrationConnection"
  end

  class OrganizationMembershipRecord < Record
    self.table_name = "OrganizationMembership"
  end

  class RefreshTokenRecord < Record
    self.table_name = "RefreshToken"
  end

  class ApiKeyRecord < Record
    self.table_name = "ApiKey"
  end

  class ProjectRecord < Record
    self.table_name = "Project"
  end

  class WorkerRecord < Record
    self.table_name = "Worker"
  end

  class WorkerSessionRecord < Record
    self.table_name = "WorkerSession"
  end

  class RunRecord < Record
    self.table_name = "Run"
  end

  class EventRecord < Record
    self.table_name = "Event"
  end

  class LogLineRecord < Record
    self.table_name = "LogLine"
  end

  class GithubWebhookDeliveryRecord < Record
    self.table_name = "GithubWebhookDelivery"
  end

  class JobRecord < Record
    self.table_name = "Job"
  end

  class DiscordNotificationTargetRecord < Record
    self.table_name = "DiscordNotificationTarget"
  end

  class DiscordPullRequestThreadRecord < Record
    self.table_name = "DiscordPullRequestThread"
  end

  class DiscordFeedbackAddressedEventRecord < Record
    self.table_name = "DiscordFeedbackAddressedEvent"
  end
end
