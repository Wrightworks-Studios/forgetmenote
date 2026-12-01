import onest from './fonts/Onest.woff2';
import fraunces from './fonts/Fraunces.woff2';
import serif from './fonts/SourceSerif4-Roman.woff2';
import italic from './fonts/SourceSerif4-Italic.woff2';

export function readerAppearance(reader) {
  const style = getComputedStyle(reader);
  const tokens = {};
  for (const name of ['bg', 'surface', 'text', 'muted', 'border', 'accent', 'ui-font', 'reading-font', 'brand-font']) {
    tokens[name] = style.getPropertyValue('--' + name).trim();
  }
  tokens['reading-size'] = reader.matches('.prose') ? style.fontSize : style.getPropertyValue('--reading-size').trim();
  tokens['color-scheme'] = style.colorScheme;
  return {theme: document.documentElement.dataset.theme, tokens};
}

// The trusted reader fetches only its own bundled fonts. Blobs can be shared
// across frames without opening the artifact's network policy.
let fonts;
export function readerFonts() {
  fonts ??= Promise.all([
    ['Onest', 'normal', onest],
    ['Fraunces', 'normal', fraunces],
    ['Source Serif 4', 'normal', serif],
    ['Source Serif 4', 'italic', italic]
  ].map(async ([family, style, url]) => {
    const response = await fetch(url);
    if (!response.ok) throw Error('Reader font unavailable');
    return {family, style, file: await response.blob()};
  })).catch(() => {
    fonts = undefined;
    return [];
  });
  return fonts;
}
