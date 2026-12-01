import {readFile} from 'node:fs/promises';
import {editorText, fillSource} from './editor-text.mjs';
import {test, expect} from '@playwright/test';
import http from 'node:http';
// Each worker owns an app; baseline reset makes cases independent within it.
test.describe.configure({mode: 'parallel'});
import {origin, api, login, edit, useEditorApp} from './editor-fixture.mjs';
useEditorApp();

const viewNote = (title, source) => `# ${title}\n\nAn interactive view.\n\n\`\`\`view\n${source.trim()}\n\`\`\`\n`;
const frame = page => page.frameLocator('iframe.note-view-frame');
async function openNote(page, path, content) {
  const note = await api('/p/default/api/note', {path, content, revision: ''});
  await login(page);
  await page.goto(origin + '/?project=default&note=' + path);
  await expect(page.locator('.note-view')).toBeVisible();
  return note;
}
// A real server on another origin stands for the outside world: it records
// every request that leaves the browser. Chromium reports some attempts that
// the view's policy then blocks as requests, so only arrivals count.
async function outsideServer() {
  const hits = [];
  const server = http.createServer((request, response) => {
    hits.push(request.url);
    response.end('reached');
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  return {url: `http://127.0.0.1:${server.address().port}`, hits, close: () => server.close()};
}

test('a view reads its own notebook through the bridge and sizes its frame', async ({page}) => {
  await api('/p/default/api/note', {path: 'views/source.md', content: '# Wombat facts\n\nThey dig.\n', revision: ''});
  await api('/p/default/api/note', {path: 'elsewhere/other.md', content: '# Other\n', revision: ''});
  const note = await openNote(
    page,
    'views/bridge.md',
    viewNote(
      'Bridge',
      `
<pre id="out">waiting</pre>
<div style="height: 600px"></div>
<script>
const settle = promise => promise.then(value => value, error => 'error: ' + error.message);
async function found() {
  for (let attempt = 0; attempt < 60; attempt++) {
    const hits = await fmn.notes.search('Wombat');
    if (hits.length) return hits.map(hit => hit.path);
    await new Promise(resolve => setTimeout(resolve, 500));
  }
  return [];
}
Promise.all([
  fmn.notes.list('views'),
  fmn.notes.read('views/source.md'),
  fmn.theme(),
  settle(fmn.notes.read('../outside.md')),
  settle(fmn.notes.read('assets/picture.png')),
  found()
]).then(([list, source, theme, parentPath, asset, search]) => {
  document.getElementById('out').textContent = JSON.stringify({
    list: list.map(entry => entry.path).sort(),
    content: source.content,
    theme: theme.scheme,
    parentPath,
    asset,
    search
  });
}, error => {
  document.getElementById('out').textContent = 'failed: ' + error.message;
});
</script>
`
    )
  );
  await expect(page.locator('.note-view-label')).toHaveText('Interactive view');
  await expect(frame(page).locator('#out')).toContainText('"content"', {timeout: 40000});
  const result = JSON.parse(await frame(page).locator('#out').textContent());
  expect(result).toEqual({
    list: ['views/bridge.md', 'views/source.md'],
    content: '# Wombat facts\n\nThey dig.\n',
    theme: expect.stringMatching(/^(light|dark)$/),
    parentPath: 'error: Choose a notebook note path.',
    asset: 'error: Choose a notebook note path.',
    search: ['views/source.md']
  });
  await expect
    .poll(() => page.locator('iframe.note-view-frame').evaluate(element => element.getBoundingClientRect().height))
    .toBeGreaterThan(600);
  const open = page.locator('.note-view-bar a', {hasText: 'Open'});
  await expect(open).toHaveAttribute(
    'href',
    /\/p\/default\/api\/view\?path=views%2Fbridge\.md&revision=[0-9a-f]+&block=0$/
  );
  expect(await open.getAttribute('href')).toContain(note.revision);

  const code = page.locator('.note-view > pre');
  await expect(code).toBeHidden();
  await page.locator('.note-view-bar button', {hasText: 'Code'}).click();
  await expect(code).toBeVisible();
  await expect(code).toContainText('fmn.notes.list');

  await page.locator('.note-view-bar button', {hasText: 'Stop'}).click();
  await expect(page.locator('iframe.note-view-frame')).toHaveCount(0);
  await expect(page.locator('.note-view-status')).toHaveText('Stopped.');
  await page.locator('.note-view-bar button', {hasText: 'Run'}).click();
  await expect(frame(page).locator('#out')).toContainText('"content"', {timeout: 40000});
});

test('a view cannot reach the session, storage, page, network or forms', async ({page}) => {
  const outside = await outsideServer();
  const fromFrames = [];
  page.on('requestfinished', request => {
    if (
      request.frame() !== page.mainFrame() &&
      !request.url().includes('/api/view') &&
      !request.url().includes('/static/views/')
    )
      fromFrames.push(request.url());
  });
  await login(page);
  await page.goto(origin + '/');
  await page.evaluate(() => localStorage.setItem('fmn-view-secret', 'secret'));
  await openNote(
    page,
    'views/isolation.md',
    viewNote(
      'Isolation',
      `
<pre id="out">running</pre>
<script>
const results = {};
async function attempt(name, action) {
  try {
    results[name] = String(await action());
  } catch {
    results[name] = 'blocked';
  }
}
(async () => {
  await attempt('cookie', () => (document.cookie === '' ? 'empty' : document.cookie));
  await attempt('fetch', () => fetch('/p/default/api/notes').then(response => 'status ' + response.status));
  await attempt('storage', () => localStorage.getItem('fmn-view-secret'));
  await attempt('parent', () => parent.document.title);
  await attempt('top', () => {
    top.location.href = '/?leaked=1';
    return 'asked';
  });
  await attempt('popup', () => (window.open('OUTSIDE/popup') === null ? 'null' : 'opened'));
  await attempt('form', () => {
    const form = document.createElement('form');
    form.method = 'post';
    form.action = 'OUTSIDE/form';
    document.body.append(form);
    form.submit();
    return 'asked';
  });
  await attempt(
    'image',
    () =>
      new Promise(resolve => {
        const image = new Image();
        image.onload = () => resolve('loaded');
        image.onerror = () => resolve('failed');
        image.src = 'OUTSIDE/pixel.png';
      })
  );
  document.getElementById('out').textContent = JSON.stringify(results);
})();
</script>
`.replaceAll('OUTSIDE', outside.url)
    )
  );
  await expect(frame(page).locator('#out')).toContainText('"image"');
  const results = JSON.parse(await frame(page).locator('#out').textContent());
  expect(results).toMatchObject({
    cookie: 'blocked',
    fetch: 'blocked',
    storage: 'blocked',
    parent: 'blocked',
    popup: 'null',
    image: 'failed'
  });
  expect(page.url()).not.toContain('leaked');
  expect(page.context().pages()).toHaveLength(1);
  expect(outside.hits).toEqual([]);
  expect(fromFrames).toEqual([]);
  outside.close();
});

test('a view that navigates its frame gets no session and no bridge', async ({page}) => {
  const outside = await outsideServer();
  await api('/p/default/api/note', {
    path: 'views/second.md',
    content: viewNote('Second', `<p id="second">second</p>`),
    revision: ''
  });
  // Its own navigations carry no session, and the app refuses to be framed.
  const refused = page.waitForResponse(response => response.url().includes('views%2Fsecond.md'));
  await openNote(
    page,
    'views/leaves.md',
    viewNote('Leaves', `<script>location.href = '/p/default/api/view?path=views%2Fsecond.md&block=0';</script>`)
  );
  const response = await refused;
  expect(response.status()).toBe(401);
  expect(response.request().headers().cookie).toBeUndefined();
  await expect(frame(page).locator('#second')).toHaveCount(0);

  // The app page only frames its own origin, so leaving for another is refused.
  const blocked = page.waitForEvent(
    'console',
    message => message.text().includes(outside.url) && message.text().includes('frame-src')
  );
  await openNote(
    page,
    'views/outside.md',
    viewNote(
      'Outside',
      `<p id="outside">here</p><script>setTimeout(() => { location.href = '${outside.url}/leak?from=view'; }, 0);</script>`
    )
  );
  expect((await blocked).text()).toContain('has been blocked');
  expect(outside.hits).toEqual([]);
  outside.close();
});

test('a frame that loads a second document is stopped', async ({page}) => {
  await openNote(page, 'views/reloaded.md', viewNote('Reloaded', `<p id="first">first</p>`));
  await expect(frame(page).locator('#first')).toHaveText('first');
  await page.locator('iframe.note-view-frame').evaluate(element => {
    element.src = element.src;
  });
  await expect(page.locator('.note-view-status')).toHaveText('This view left its page and was stopped.');
  await expect(page.locator('iframe.note-view-frame')).toHaveCount(0);
});

test('a view stops answering a call storm after its budget', async ({page}) => {
  await openNote(
    page,
    'views/storm.md',
    viewNote(
      'Storm',
      `
<pre id="out">running</pre>
<script>
Promise.allSettled(Array.from({length: 125}, () => fmn.theme())).then(results => {
  const refused = results.filter(result => result.status === 'rejected');
  document.getElementById('out').textContent = refused.length + ' refused: ' + (refused[0]?.reason.message || '');
});
</script>
`
    )
  );
  await expect(frame(page).locator('#out')).toHaveText('5 refused: Too many calls; wait a minute and try again.');
});

test('an edited view runs its draft in the same sandbox', async ({page}) => {
  await openNote(page, 'views/draft.md', viewNote('Draft', `<p id="state">saved</p>`));
  await expect(frame(page).locator('#state')).toHaveText('saved');
  await edit(page);
  await fillSource(page, (await editorText(page)).replace('>saved<', '>drafted<'));
  const posted = page.waitForRequest(
    request => request.method() === 'POST' && request.url().endsWith('/api/view/preview')
  );
  await page.locator('#mode').click();
  await posted;
  await expect(frame(page).locator('#state')).toHaveText('drafted');
  await expect(page.locator('.note-view-bar a', {hasText: 'Open'})).toHaveCount(0);
});

test('an HTML dashboard embeds a chart, links to its original and edits its source', async ({page}) => {
  await api('/p/default/api/note', {
    path: 'charts/summary.html',
    content:
      '<!doctype html><meta name="fmn-id" content="abcde000000000000000000000000001"><title>Summary</title><h1>Summary chart</h1><p id="notes"></p><script>fmn.notes.list().then(rows => document.querySelector("#notes").textContent = rows.length + " notes")</script>',
    revision: ''
  });
  await api('/p/default/api/note', {
    path: 'weekly.html',
    content:
      '<!doctype html><title>Weekly</title><h1>Weekly dashboard</h1><fmn-embed src="charts/summary.html"></fmn-embed>',
    revision: ''
  });
  await login(page);
  await page.goto(origin + '/?project=default&note=weekly.html');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  await expect(
    shell.frameLocator('iframe[title="weekly.html"]').getByRole('heading', {name: 'Weekly dashboard'})
  ).toBeVisible();
  await expect(shell.frameLocator('iframe[title="Summary"]').locator('#notes')).toContainText('notes');
  await shell.getByRole('link', {name: 'Open original'}).click();
  await expect(page).toHaveURL(/note=charts%2Fsummary.html/);
  await page.locator('#mode').click();
  await expect(page.getByRole('textbox', {name: 'HTML content'})).toContainText('Summary chart');
  await fillSource(page, '<nav><a href="chart.html">Chart link</a></nav><script>hiddenPreviewText</script>');
  await page.locator('#mode').click();
  await expect(page.locator('#preview')).toContainText('Unsaved preview');
  await expect(page.locator('#preview')).toContainText('Chart link');
  await expect(page.locator('#preview')).not.toContainText('hiddenPreviewText');
  await expect(page.locator('#preview a, #preview iframe')).toHaveCount(0);
});

test('the starter dashboards share one chart and independently select weekly and monthly data', async ({page}) => {
  // Privacy-focused browsers can block script requests from an opaque frame.
  await page.route('**/static/views/**', route => route.abort('blockedbyclient'));
  for (const name of ['Start-here.md', 'delivery-chart.html', 'weekly.html', 'monthly.html']) {
    const content = await readFile(new URL('../../docs/examples/artifacts/' + name, import.meta.url), 'utf8');
    await api('/p/default/api/note', {path: 'Artifacts/' + name, content, revision: ''});
  }
  await login(page);
  for (const [name, days, count] of [
    ['weekly', 7, 32],
    ['monthly', 30, 140]
  ]) {
    await page.goto(origin + '/?project=default&note=Artifacts/' + name + '.html');
    const chart = page
      .frameLocator('iframe[title="HTML artifact"]')
      .frameLocator('iframe[title="Delivery by channel"]');
    await expect(chart.locator('#period')).toContainText(days + ' days');
    await expect(chart.locator('#source')).toContainText('Sample data');
    await expect(chart.locator('output').first()).toHaveText(String(count));
    await expect(chart.locator('output').last()).toBeInViewport();
  }
});

test('the HTML editor creates a shared draft and inserts reusable notebook references', async ({page}) => {
  await api('/p/default/api/note', {
    path: 'chart.html',
    content: '<title>Existing chart</title><meta name="fmn-id" content="a0000000000000000000000000000001">',
    revision: ''
  });
  await login(page);
  await page.goto(origin + '/?project=default');
  await page.locator('#new-note').click();
  await page.locator('#new-format').selectOption('html');
  await page.locator('#new-container').selectOption('draft');
  await page.locator('#new-name').fill('new');
  await page.locator('#new-submit').click();
  const editor = page.getByRole('textbox', {name: 'HTML content'});
  await expect(editor).toContainText('fmn-container');
  await editor.press('Control+End');
  await page.getByRole('button', {name: 'Embed artifact'}).click();
  const picker = page.locator('#notebook-link-dialog');
  await picker.getByRole('button', {name: 'Existing chart'}).click();
  await picker.getByRole('button', {name: 'Insert chart'}).click();
  await expect(editor).toContainText('<fmn-embed src=');
  await expect(editor).toContainText('noteId=a0000000000000000000000000000001');
  await page.locator('#mode').click();
  await expect(page.locator('#preview')).toContainText('Private preview');
  await expect(page.locator('#preview iframe')).toHaveCount(0);
  await page.locator('#mode').click();
  await page.locator('#save').click();
  await expect(page.locator('#save')).toBeDisabled();
  await page.locator('#mode').click();
  await expect(
    page.frameLocator('iframe[title="HTML artifact"]').getByRole('link', {name: 'Open original'})
  ).toBeVisible();
});

test('a dashboard reads charts on open and Refresh, preserving a relative revision pin', async ({page}) => {
  const old = await api('/p/default/api/note', {
    path: 'chart.html',
    content: '<title>Series</title><p>First reading</p>',
    revision: ''
  });
  await api('/p/default/api/note', {
    path: 'compare.html',
    content:
      '<title>Compare</title><fmn-embed src="chart.html"></fmn-embed><fmn-embed src="/chart.html?fmn-rev=' +
      old.revision +
      '"></fmn-embed>',
    revision: ''
  });
  await login(page);
  await page.clock.install();
  await page.goto(origin + '/?project=default&note=compare.html');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  const charts = shell.locator('iframe[title="Series"]');
  await expect(charts.first().contentFrame().locator('p')).toHaveText('First reading');
  await expect(charts.last().contentFrame().locator('p')).toHaveText('First reading');
  await api('/p/default/api/note', {
    path: 'chart.html',
    content: '<title>Series</title><p>Second reading</p>',
    revision: old.revision
  });
  await page.clock.fastForward('05:01');
  await expect(charts.first().contentFrame().locator('p')).toHaveText('First reading');
  await page.getByRole('button', {name: 'Refresh', exact: true}).click();
  await expect(charts.first().contentFrame().locator('p')).toHaveText('Second reading');
  await expect(charts.last().contentFrame().locator('p')).toHaveText('First reading');
});

test('HTML dashboards and embedded charts follow reader appearance and preserve authored styles', async ({page}) => {
  await api('/p/default/api/note', {
    path: 'appearance-chart.html',
    revision: '',
    content:
      '<title>Plot</title><style>.series {color:rebeccapurple; font-family:monospace}</style><p class="series">Series A</p><button>Details</button><output></output><script>document.addEventListener("fmn-appearancechange", () => document.querySelector("output").textContent = document.documentElement.dataset.fmnTheme)</script>'
  });
  await api('/p/default/api/note', {
    path: 'appearance.html',
    revision: '',
    content:
      '<title>Report</title><h1>Report</h1><a href="appearance-chart.html">Chart</a><fmn-embed src="appearance-chart.html"></fmn-embed>'
  });
  await page.emulateMedia({colorScheme: 'light'});
  await login(page);
  await page.goto(origin + '/?project=default&note=appearance.html');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  const report = shell.frameLocator('iframe[title="appearance.html"]');
  const chart = shell.frameLocator('iframe[title="Plot"]');
  const open = shell.getByRole('link', {name: 'Open original'});
  await expect(open).toBeVisible();
  // Use the actual reader settings while the frames are still on screen.
  await page.locator('#account-actions-toggle').click();
  await page.locator('#account-open').click();
  await page.locator('#reading-font').selectOption('onest');
  await page.locator('#font-size').selectOption('22px');
  for (const [theme, scheme] of [
    ['dark', 'dark'],
    ['parchment', 'light'],
    ['light', 'light']
  ]) {
    await page.locator('#theme input[value=' + theme + ']').check();
    const palette = await page.evaluate(() => {
      const color = name => {
        const probe = document.createElement('span');
        probe.style.color = 'var(--' + name + ')';
        document.body.append(probe);
        const result = getComputedStyle(probe).color;
        probe.remove();
        return result;
      };
      return {text: color('text'), paper: color('surface'), accent: color('accent')};
    });
    for (const frame of [report, chart]) {
      await expect(frame.locator('body')).toHaveCSS('background-color', palette.paper);
      await expect(frame.locator('body')).toHaveCSS('color', palette.text);
      await expect(frame.locator('body')).toHaveCSS('font-family', /Onest/);
      await expect(frame.locator('body')).toHaveCSS('font-size', '22px');
      await expect(frame.locator('html')).toHaveCSS('color-scheme', scheme);
    }
    await expect(report.locator('a')).toHaveCSS('color', palette.accent);
    await expect(shell.locator('a')).toHaveCSS('color', palette.accent);
    await expect(chart.locator('output')).toHaveText(theme);
    await expect(chart.locator('.series')).toHaveCSS('color', 'rgb(102, 51, 153)');
    await expect(chart.locator('.series')).toHaveCSS('font-family', 'monospace');
  }
  await page.locator('#reading-font').selectOption('serif');
  await page.keyboard.press('Escape');
  await expect(open).toBeVisible();
  await expect(chart.locator('body')).toHaveCSS('font-family', /Source Serif 4/);
  await expect
    .poll(() =>
      chart.locator('body').evaluate(async el => {
        const faces = await el.ownerDocument.fonts.load('italic 18px "Source Serif 4"');
        return faces.some(face => face.status === 'loaded');
      })
    )
    .toBe(true);
  await expect
    .poll(() =>
      report.locator('body').evaluate(async el => {
        const faces = await el.ownerDocument.fonts.load('18px Onest');
        return faces.some(face => face.status === 'loaded');
      })
    )
    .toBe(true);
});
