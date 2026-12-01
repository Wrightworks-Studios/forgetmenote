// This empty sandbox receives the draft on-device. Its frame-src policy
// confines even self-navigation of the nested authored document.
// Installed only inside a Run preview document. All values come from its own
// optional inline sample; this function has no channel to the reader.
function previewBridge() {
  const sample = () =>
    JSON.parse(document.querySelector('script[type="application/json"][data-fmn-preview]')?.textContent || '{}');
  const value = (group, name) => {
    const values = sample()[group] || {};
    if (!Object.hasOwn(values, name)) throw Error('Add a local preview sample for ' + name + '.');
    return values[name];
  };
  const savedOnly = async () => {
    throw Error('Open the saved artifact to use this action.');
  };
  let route = {view: '', item: ''};
  window.fmn = {
    filters: async () => sample().filters || {},
    theme: async () => ({scheme: document.documentElement.dataset.fmnTheme === 'dark' ? 'dark' : 'light'}),
    shared: {read: async (name) => ({value: value('shared', name), revision: '', editable: false}), save: savedOnly},
    data: {
      read: async (name) => ({
        data: value('datasets', name),
        receipt: {complete: true, verification: 'preview', time: new Date().toISOString()}
      })
    },
    route: {
      current: async () => route,
      go: async (view, item = '') => {
        route = {view, item};
        document.dispatchEvent(new CustomEvent('fmn-routechange', {detail: route}));
        return route;
      }
    },
    notes: {read: savedOnly, list: savedOnly, search: savedOnly},
    files: {download: savedOnly}
  };
}
let fontStyles = Promise.resolve('');
addEventListener('message', async (event) => {
  if (event.source !== parent) return;
  if (event.data?.fonts) {
    fontStyles = Promise.all(
      event.data.fonts.map(
        ({family, style, file}) =>
          new Promise((resolve) => {
            const reader = new FileReader();
            reader.onload = () =>
              resolve(
                '@font-face{font-family:"' +
                  family +
                  '";font-style:' +
                  style +
                  ';font-weight:100 900;src:url(' +
                  reader.result +
                  ')}'
              );
            reader.onerror = () => resolve('');
            reader.readAsDataURL(file);
          })
      )
    ).then((rules) => rules.join(''));
    return;
  }
  if (!event.data?.preview) return;
  const {source, run, tokens, theme} = event.data.preview;
  const frame = document.createElement('iframe');
  frame.title = 'Draft document';
  frame.setAttribute('sandbox', run ? 'allow-scripts' : '');
  const palette = document.createElement('style');
  const rule = document.createElement('span').style;
  for (const [name, value] of Object.entries(tokens)) rule.setProperty('--fmn-' + name, value);
  palette.textContent =
    ':root{' + rule.cssText + '}' + document.querySelector('#defaults').textContent + (await fontStyles);
  // Keep authored markup in the inner frame. In particular, never parse it
  // with DOMParser in a document that has network or session access.
  const bridge = document.createElement('script');
  bridge.textContent = '(' + previewBridge.toString() + ')()';
  frame.srcdoc =
    '<!doctype html><html data-fmn-theme="' +
    theme +
    '"><head>' +
    palette.outerHTML +
    (run ? bridge.outerHTML : '') +
    '</head>' +
    source;
  document.body.replaceChildren(frame);
});
