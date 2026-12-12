// Filling a <select> whose options arrive from the server.

// setOptions replaces a select's options and, when `want` names one of the
// new options, selects it. A value set before the options exist matches
// nothing, and the browser then shows the first option, so a caller that
// wants a particular entry has to pass it here rather than set it beforehand.
// A `want` that is not among the options leaves the browser's choice alone.
export function setOptions(sel, html, want = '') {
  sel.innerHTML = html;
  if (want && [...sel.options].some((o) => o.value === want)) sel.value = want;
}
