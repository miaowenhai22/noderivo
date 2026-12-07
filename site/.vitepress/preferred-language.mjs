// Also embedded as a classic script in the static landing page. Keep this function self-contained.
export function redirectToPreferredLanguage() {
  const root = document.documentElement
  if (root.hidden) return
  const preferences = navigator.languages?.length ? navigator.languages : [navigator.language]
  const language = preferences
    .map(tag => tag.toLowerCase().split('-')[0])
    .find(tag => tag === 'zh' || tag === 'en') || 'en'
  location.replace('/' + language + '/' + location.search + location.hash)
  root.hidden = true
  // A cached document may be restored when navigating back.
  window.addEventListener('pageshow', event => { if (event.persisted) root.hidden = false })
}
