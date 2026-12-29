// The page for people who only want their desktop (/desk): the same app without
// the tree, the dock and the palette. It shows their desktops and the consoles
// of those, and starts at their desktops instead of the datacenter.
// It hides things and grants nothing: the server decides who may do what.

export const onDesk = () => /^\/desk\/?$/.test(globalThis.location?.pathname || '');

/** Where the page starts, and where it goes when a guest is gone. */
export const home = () => ({ type: onDesk() ? 'desktops' : 'dc' });

/** What the page may show of what a link asks for. */
export function allowed(selected) {
  if (!onDesk() || ['desktops', 'vm', 'ct'].includes(selected.type)) return selected;
  return home();
}
