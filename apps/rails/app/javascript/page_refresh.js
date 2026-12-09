import { Turbo } from "@hotwired/turbo-rails"

// Broadcast page refreshes start a Turbo visit, and a visit stops any form
// submission still in flight. The server has already acted on that submission,
// but its response, with the confirmation or a credential shown only once, is
// thrown away. Refreshes wait until pending submissions have been handled.
// When a refresh does re-render the page, the flash message the operator is
// reading stays in place, because the refreshed page cannot render it again.
const session = Turbo.session
const refresh = session.debouncedRefresh?.bind(session)
const submissions = new Set()
let deferredRefresh = null
let refreshing = false
let refreshVisit = false

function startRefresh(url, options) {
  refreshing = true
  try {
    refresh(url, options)
  } finally {
    refreshing = false
  }
}

function nextFrame() {
  return new Promise((resolve) => requestAnimationFrame(() => resolve()))
}

async function settle(submission, response) {
  try {
    await response?.responseHTML
  } catch (_error) {
    // Turbo reports response failures itself.
  }
  await nextFrame()
  submissions.delete(submission)
  if (submissions.size === 0 && deferredRefresh) {
    const [url, options] = deferredRefresh
    deferredRefresh = null
    startRefresh(url, options)
  }
}

function keepFlash(newBody) {
  const shown = document.getElementById("flash")
  const next = newBody.querySelector("#flash")
  if (shown?.children.length && next && next.children.length === 0) {
    next.replaceChildren(...Array.from(shown.children, (message) => message.cloneNode(true)))
  }
}

if (refresh) {
  session.debouncedRefresh = (url, options) => {
    if (submissions.size > 0) {
      deferredRefresh = [url, options]
    } else {
      startRefresh(url, options)
    }
  }
  session.pageRefreshDebouncePeriod = session.pageRefreshDebouncePeriod

  addEventListener("turbo:submit-start", ({ detail }) => {
    submissions.add(detail.formSubmission)
    refreshVisit = false
  })
  addEventListener("turbo:submit-end", ({ detail }) => settle(detail.formSubmission, detail.fetchResponse))
  addEventListener("turbo:visit", () => { refreshVisit = refreshing })
  addEventListener("turbo:before-render", ({ detail }) => {
    if (refreshVisit && !detail.isPreview) keepFlash(detail.newBody)
  })
  addEventListener("turbo:load", () => { refreshVisit = false })
}
