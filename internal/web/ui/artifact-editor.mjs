import {readerAppearance, readerFonts} from './artifact-appearance.mjs';
import {element} from './dom.mjs';

export function mountArtifactPreview({host, editor, url}) {
  const run = element('button', 'Run preview', {type: 'button', class: 'quiet'});
  const frame = element('iframe', undefined, {title: 'HTML editor preview', sandbox: 'allow-scripts', src: url});
  frame.referrerPolicy = 'no-referrer';
  let ready = false,
    timer;
  function draw(scripts = false) {
    if (!ready || !frame.isConnected) return;
    const appearance = readerAppearance(host, run);
    frame.contentWindow.postMessage({preview: {source: editor.value, run: scripts, ...appearance}}, '*');
  }
  function update() {
    clearTimeout(timer);
    timer = setTimeout(() => draw(), 200);
  }
  run.onclick = () => {
    editor.takeInput();
    clearTimeout(timer);
    draw(true);
  };
  frame.onload = async () => {
    const fonts = await readerFonts();
    if (!frame.isConnected) return;
    frame.contentWindow.postMessage({fonts}, '*');
    ready = true;
    draw();
  };
  host.replaceChildren(run, frame);
  const observer = new MutationObserver(update);
  observer.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ['data-theme', 'data-reading-font', 'style']
  });
  return {
    updateDraft: update,
    destroy() {
      clearTimeout(timer);
      observer.disconnect();
      frame.remove();
    }
  };
}

const snippets = {
  heading: ['<h2>', '</h2>', 'Heading'],
  section: ['<section>\n  ', '\n</section>', '<h2>Section</h2>'],
  list: ['<ul>\n  <li>', '</li>\n</ul>', 'Item'],
  table: [
    '<table>\n  <thead><tr><th>Heading</th></tr></thead>\n  <tbody><tr><td>',
    '</td></tr></tbody>\n</table>',
    'Value'
  ],
  button: ['<button type="button">', '</button>', 'Button'],
  style: ['<style>\n  ', '\n</style>', 'section { padding: 1rem; }']
};
export function insertArtifactSnippet(editor, name) {
  if (editor.readOnly || !snippets[name]) return;
  if (editor.shownFormat === 'visual') editor.choose('source');
  const {start, end} = editor.selection();
  const [before, after, placeholder] = snippets[name];
  const body = editor.value.slice(start, end) || placeholder;
  editor.undoControls.boundary();
  editor.setRangeText(before + body + after, start, end, 'end');
  editor.undoControls.boundary();
  editor.selectRange(editor.value, start + before.length, start + before.length + body.length);
}
