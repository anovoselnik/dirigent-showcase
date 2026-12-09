// The public pages load Turbo and the waitlist announcements only, not the
// authenticated application's controllers.
import "@hotwired/turbo-rails"
import { Application } from "@hotwired/stimulus"
import WaitlistController from "marketing/waitlist_controller"

Application.start().register("waitlist", WaitlistController)
