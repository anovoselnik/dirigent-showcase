import { Controller } from "@hotwired/stimulus"

export default class extends Controller {
  static targets = ["feedback", "pending", "retry"]

  connect() {
    if (this.hasFeedbackTarget) this.feedbackTarget.focus()
  }

  pending() {
    this.element.setAttribute("aria-busy", "true")
    this.pendingTarget.hidden = false
    this.retryTarget.hidden = true
  }

  finished(event) {
    this.element.removeAttribute("aria-busy")
    this.pendingTarget.hidden = true
    if (!event.detail.fetchResponse) {
      this.retryTarget.hidden = false
      this.retryTarget.focus()
    }
  }
}
