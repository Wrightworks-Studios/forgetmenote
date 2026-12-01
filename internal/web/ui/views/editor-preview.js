// This empty sandbox receives the draft on-device. Its frame-src policy
// confines even self-navigation of the nested authored document.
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
  frame.srcdoc = '<!doctype html><html data-fmn-theme="' + theme + '"><head>' + palette.outerHTML + '</head>' + source;
  document.body.replaceChildren(frame);
});
