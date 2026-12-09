import { Controller } from "@hotwired/stimulus"

export default class extends Controller {
  connect() {
    this.breakpoint = window.matchMedia("(max-width: 760px)")
    this.resize = () => { this.element.open = !this.breakpoint.matches }
    this.resize()
    this.breakpoint.addEventListener("change", this.resize)
  }

  disconnect() {
    this.breakpoint.removeEventListener("change", this.resize)
  }
}
