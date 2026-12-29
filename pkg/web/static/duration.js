// How long a time is, in the largest units that are useful. A grace time of a
// pool can be days (#1058).

// timeParts splits seconds into [count, unit] pairs: minutes up to two hours,
// then hours and minutes, and from two days on days and hours.
export function timeParts(seconds) {
  const mins = Math.round(seconds / 60);
  if (mins < 120) return [[mins, 'minute']];
  const hours = Math.round(mins / 60);
  const parts = mins < 48 * 60
    ? [[Math.floor(mins / 60), 'hour'], [mins % 60, 'minute']]
    : [[Math.floor(hours / 24), 'day'], [hours % 24, 'hour']];
  return parts.filter(([n]) => n > 0);
}
