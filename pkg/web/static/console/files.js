// Files for the guest: dropped on its console, or chosen with the button. Only
// a VM with Corral's integrated display takes them, and only if somebody
// allowed it for the VM. Unit tests: pkg/web/jstest/files.test.mjs.

import { api, filesURL } from '../api.js';

const LARGEST = 4 * 1024 ** 3; // kubevirt.MaxGuestFile

// A VM on another Corral takes files on its own Corral only.
export const takesFiles = (vm) => !!vm?.displayFiles && !vm.peer;

/** The files of a drop, and whether there was a folder, which cannot go. */
export function droppedFiles(transfer) {
  const items = [...(transfer?.items || [])].filter((i) => i.kind === 'file');
  if (!items.length) return { files: [...(transfer?.files || [])], folder: false };
  const files = [];
  let folder = false;
  for (const i of items) {
    if (i.webkitGetAsEntry?.()?.isDirectory) folder = true;
    else if (i.getAsFile()) files.push(i.getAsFile());
  }
  return { files, folder };
}

/** Sends files one after the other, and says what happens. */
export async function sendFiles(vm, files, say, send = api) {
  let sent = 0;
  for (const file of files) {
    if (file.size > LARGEST) {
      say(`${file.name} is larger than 4 GB. Use scp for it.`);
      return sent;
    }
    say(files.length === 1 ? `Sending ${file.name}…` : `Sending ${file.name} (${sent + 1} of ${files.length})…`);
    try {
      await send(filesURL(vm, file.name), { method: 'POST', body: file, headers: { 'Content-Type': 'application/octet-stream' } });
    } catch (e) {
      say(`${file.name} did not arrive: ${e.message}`);
      return sent;
    }
    sent++;
  }
  if (sent) say(`${vm.name} has ${sent === 1 ? files[0].name : `the ${sent} files`}, normally in Downloads.`);
  return sent;
}
