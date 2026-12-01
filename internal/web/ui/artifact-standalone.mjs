import {request, post, notebookPath} from './request.mjs';
import {isArtifact} from './artifact-path.mjs';
import {renderArtifact} from './artifact-reader.mjs';

// The saved edition opens independently of this browser's editor or drafts.
export async function openStandalone(root, notebook, query, canEdit) {
  if (!notebook) throw Error('Notebook unavailable or access denied.');
  const base = notebookPath(notebook.id);
  const resolve = (ref) => post(notebookPath(ref.project) + '/api/notebook-links/resolve', ref);
  const ref = await resolve({
    project: notebook.id,
    path: query.get('note') || '',
    noteId: query.get('noteId') || '',
    revision: query.get('revision') || ''
  });
  if (!isArtifact(ref.path)) throw Error('Choose an HTML artifact.');
  const doc = await request(base + '/api/note?' + new URLSearchParams({path: ref.path, revision: ref.revision || ''}));
  root.closest('#document').hidden = false;
  document.body.classList.add('artifact-standalone');
  document.title = doc.title || ref.path;
  renderArtifact(root, {
    project: notebook.id,
    path: ref.path,
    revision: doc.revision,
    source: doc.content,
    noteURL: ref.url,
    editable: canEdit && !ref.revision,
    standalone: true,
    authorityGeneration: notebook.authorityGeneration,
    openNote: async (note) => location.assign((await resolve(note)).url)
  });
}
