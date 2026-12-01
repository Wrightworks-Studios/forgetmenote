import {element, button} from './dom.mjs';
import {dialogShell, openDialog} from './overlay.mjs';
import {post, request, notebookPath} from './request.mjs';

// Only the JSON inside this single fenced block is writable. The author
// opts in at both ends; headings, identity and prose stay with the data note.
const block = /^(```json fmn-data\r?\n)([\s\S]*?)^(```[ \t]*\r?$)/gm;
function dataBlock(content) {
  const found = [...content.matchAll(block)];
  if (found.length !== 1) throw Error('The data note needs exactly one json fmn-data block.');
  const match = found[0];
  return {value: JSON.parse(match[2]), start: match.index + match[1].length, length: match[2].length};
}
function review(project, path, before, after, signal) {
  const dialog = dialogShell('Review shared data', {transient: true});
  const details = (label, value) => {
    const section = element('details');
    section.append(element('summary', label), element('pre', JSON.stringify(value, null, 2)));
    return section;
  };
  const proposed = details('Proposed data', after);
  proposed.open = true;
  dialog.append(
    element('p', 'Save a version of ' + path + ' in ' + project + ' for everyone who can read this notebook?'),
    details('Version used for this edit', before),
    proposed
  );
  return new Promise((resolve) => {
    const stop = () => dialog.close();
    dialog.append(
      button('Cancel', stop, {class: 'quiet'}),
      button('Save shared data', () => dialog.close('save'))
    );
    signal.addEventListener('abort', stop, {once: true});
    dialog.addEventListener(
      'close',
      () => {
        signal.removeEventListener('abort', stop);
        resolve(dialog.returnValue === 'save' && !signal.aborted);
      },
      {once: true}
    );
    openDialog(dialog);
  });
}
export async function sharedArtifactData(state, binding, args, saving, editable) {
  if (!binding || binding.project !== state.project) throw Error('Choose a declared data note in this notebook.');
  const base = notebookPath(state.project) + '/api/note',
    signal = state.controller.signal;
  const canWrite = !!(editable && binding.write && !binding.revision);
  if (saving && (!canWrite || !navigator.userActivation.isActive || !/^[0-9a-f]{40}$/.test(args.revision)))
    throw Error('An editor must choose a current data note to review a change.');
  const target = binding.noteId
    ? await post(
        notebookPath(state.project) + '/api/notebook-links/resolve',
        {project: binding.project, path: binding.path, noteId: binding.noteId, revision: binding.revision},
        {signal}
      )
    : binding;
  if (target.project !== state.project || !target.path.endsWith('.md') || target.path.startsWith('Trash/'))
    throw Error('Choose a Markdown data note.');
  const params = new URLSearchParams({path: target.path, revision: saving ? args.revision : binding.revision});
  const doc = await request(base + '?' + params, {signal});
  const {value, start, length} = dataBlock(doc.content);
  if (!saving) return {value, revision: doc.revision, editable: canWrite};
  const next = JSON.stringify(args.value, null, 2);
  if (!next || new Blob([next]).size > 1024 * 1024) throw Error('Choose up to 1 MiB of JSON data.');
  const proposed = JSON.parse(next);
  if (signal.aborted || !(await review(state.project, doc.path, value, proposed, signal)))
    throw Error('Change canceled.');
  const content = doc.content.slice(0, start) + next + '\n' + doc.content.slice(start + length);
  const saved = await post(base, {path: doc.path, revision: doc.revision, requireCheckpoint: true, authorityGeneration: state.authorityGeneration, content}, {signal});
  return {value: proposed, revision: saved.revision, editable: true};
}
