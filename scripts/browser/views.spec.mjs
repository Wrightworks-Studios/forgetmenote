import {checkArtifactAppearance} from './artifact-appearance.mjs';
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

test('a dashboard and its optional original link open full notes in new tabs', async ({page}) => {
  await api('/p/default/api/note', {
    path: 'charts/summary.html',
    content:
      '<!doctype html><meta name="fmn-id" content="abcde000000000000000000000000001"><title>Summary</title><h1>Summary chart</h1><p id="notes"></p><script>fmn.notes.list().then(rows => document.querySelector("#notes").textContent = rows.length + " notes")</script>',
    revision: ''
  });
  await api('/p/default/api/note', {
    path: 'weekly.html',
    content:
      '<!doctype html><title>Weekly</title><h1>Weekly dashboard</h1><fmn-embed src="charts/summary.html" show-link></fmn-embed>',
    revision: ''
  });
  await login(page);
  await page.goto(origin + '/?project=default&note=weekly.html');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  await expect(
    shell.frameLocator('iframe[title="weekly.html"]').getByRole('heading', {name: 'Weekly dashboard'})
  ).toBeVisible();
  await expect(shell.frameLocator('iframe[title="Summary"]').locator('#notes')).toContainText('notes');
  const [dashboard] = await Promise.all([
    page.context().waitForEvent('page'),
    page.getByRole('link', {name: 'Open in new tab', exact: true}).click()
  ]);
  await expect(dashboard).toHaveURL(/note=weekly.html/);
  await expect(
    dashboard.frameLocator('iframe[title="HTML artifact"]').frameLocator('iframe[title="Summary"]').locator('#notes')
  ).toContainText('notes');
  await dashboard.close();
  const [chart] = await Promise.all([
    page.context().waitForEvent('page'),
    shell.getByRole('link', {name: 'Open original in new tab'}).click()
  ]);
  await expect(chart).toHaveURL(/noteId=abcde000000000000000000000000001/);
  await expect(page).toHaveURL(/note=weekly.html/);
  await chart.locator('#mode').click();
  await expect(chart.getByRole('textbox', {name: 'HTML content'})).toContainText('Summary chart');
  await fillSource(chart, '<nav><a href="chart.html">Chart link</a></nav><script>hiddenPreviewText</script>');
  await chart.locator('#mode').click();
  await expect(chart.locator('#preview')).toContainText('Unsaved preview');
  await expect(chart.locator('#preview')).toContainText('Chart link');
  await expect(chart.locator('#preview')).not.toContainText('hiddenPreviewText');
  await expect(chart.locator('#preview a, #preview iframe')).toHaveCount(0);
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
    await expect(page.frameLocator('iframe[title="HTML artifact"]').getByRole('link')).toHaveCount(0);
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
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  await expect(shell.locator('iframe[title="Existing chart"]')).toBeVisible();
  await expect(shell.getByRole('link')).toHaveCount(0);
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
      '" show-link></fmn-embed>',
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
  const [pinned] = await Promise.all([
    page.context().waitForEvent('page'),
    shell.getByRole('link', {name: 'Open original in new tab'}).click()
  ]);
  await expect(pinned).toHaveURL(new RegExp('revision=' + old.revision));
  const historical = pinned.getByRole('dialog');
  await expect(
    historical.frameLocator('iframe[title="HTML artifact"]').frameLocator('iframe[title="chart.html"]').locator('p')
  ).toHaveText('First reading');
  await expect(historical.getByRole('link', {name: 'Open in new tab'})).toHaveAttribute(
    'href',
    new RegExp('revision=' + old.revision)
  );
  await pinned.close();
});

test(
  'HTML dashboards and embedded charts follow reader appearance and preserve authored styles',
  checkArtifactAppearance
);

test('an HTML note uses the available reader pane on desktop, in focus and on mobile', async ({page}) => {
  await api('/p/default/api/note', {
    path: 'wide.html',
    revision: '',
    content:
      '<style>body{margin:0} main{min-height:var(--fmn-viewport-height);width:100%} article {max-width:28rem}</style><main><h1>Workspace</h1><article>Bounded paragraph</article></main>'
  });
  await login(page);
  await page.setViewportSize({width: 1500, height: 900});
  await page.goto(origin + '/?project=default&note=wide.html');
  const frame = page.frameLocator('iframe[title="HTML artifact"]').frameLocator('iframe[title="wide.html"]');
  async function expectFits() {
    const pane = await page.locator('#main').boundingBox();
    await expect
      .poll(() => frame.locator('main').evaluate(el => el.getBoundingClientRect().width))
      .toBeCloseTo(pane.width, 0);
    await expect
      .poll(() => frame.locator('main').evaluate(el => el.getBoundingClientRect().height))
      .toBeGreaterThan(page.viewportSize().height - 190);
    await expect
      .poll(() => frame.locator('main').evaluate(el => el.getBoundingClientRect().height))
      .toBeLessThanOrEqual(page.viewportSize().height);
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  }
  await expect(frame.getByRole('heading')).toBeVisible();
  await expectFits();
  await expect(frame.locator('article')).toHaveCSS('max-width', /px/);
  expect((await frame.locator('article').boundingBox()).width).toBeLessThan(700);
  await page.locator('#focus-toggle').click();
  await expectFits();
  await page.locator('#focus-toggle').press('Enter');
  await page.setViewportSize({width: 390, height: 700});
  await expectFits();
});

test('HTML authors preview styles and explicitly run unsaved scripts', async ({page}) => {
  await api('/p/default/api/note', {path: 'studio.html', content: '<h1>Published</h1>', revision: ''});
  await login(page);
  await page.goto(origin + '/?project=default&note=studio.html');
  await page.locator('#mode').click();
  const draft =
    '<style>h1 { color: rgb(1, 120, 90) }</style><h1>Draft</h1>' +
    '<script type="application/json" data-fmn-preview>{"shared":{"metrics":{"total":42}}}</script>' +
    '<script>fmn.shared.read("metrics").then(({value,editable})=>{document.querySelector("h1").textContent="Local total "+value.total+" · "+editable;});</script>';
  await fillSource(page, draft);
  await page.getByRole('button', {name: 'Preview', exact: true}).click();
  const preview = page.frameLocator('iframe[title="HTML editor preview"]').frameLocator('iframe');
  await expect(preview.locator('h1')).toHaveText('Draft');
  await expect(preview.locator('h1')).toHaveCSS('color', 'rgb(1, 120, 90)');
  await page.getByRole('button', {name: 'Run preview'}).click();
  await expect(preview.locator('h1')).toHaveText('Local total 42 · false');
  await page.getByRole('button', {name: 'Source', exact: true}).click();
  expect(await editorText(page)).toBe(draft);
});

test('a standalone portfolio restores child routes and saves only reviewed working data', async ({page}) => {
  for (const name of [
    'index.html',
    'partners.html',
    'workboard.html',
    'publication.html',
    'actions.md',
    'snapshot.md'
  ]) {
    const content = await readFile(new URL('../../docs/examples/artifacts/portfolio/' + name, import.meta.url), 'utf8');
    await api('/p/default/api/note', {path: 'desk/' + name, content, revision: ''});
  }
  await login(page);
  await page.goto(origin + '/?project=default&note=desk/index.html&artifact=1');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  const root = shell.frameLocator('iframe[title="desk/index.html"]');
  const partners = shell.frameLocator('iframe[title="Partner portfolio"]');
  await expect(partners.getByText('North region')).toBeVisible();
  await partners.getByRole('button', {name: 'West region'}).click();
  await expect(page).toHaveURL(/item=west/);
  await page.reload();
  await expect(partners.getByRole('heading', {name: 'West region'})).toBeVisible();
  await root.getByRole('button', {name: 'Team actions'}).click();
  const board = shell.frameLocator('iframe[title="Team workboard"]');
  await board.getByLabel('New action').fill('Check the allocation');
  await board.getByRole('button', {name: 'Review change'}).click();
  const dialog = page.getByRole('dialog', {name: 'Review shared data'});
  await expect(dialog).toContainText('desk/actions.md');
  await dialog.getByRole('button', {name: 'Cancel', exact: true}).click();
  await expect(board.getByLabel('New action')).toHaveValue('Check the allocation');
  await board.getByRole('button', {name: 'Review change'}).click();
  await dialog.getByRole('button', {name: 'Save shared data'}).click();
  await expect(board.getByRole('list')).toContainText('Check the allocation');
  await page.goBack();
  await expect(partners.getByRole('heading', {name: 'West region'})).toBeVisible();
  await page.goForward();
  await expect(board.getByRole('list')).toContainText('Check the allocation');
  // An intervening notebook edit wins even after a dashboard opens its review.
  await board.getByLabel('New action').fill('Retain this proposal');
  await board.getByRole('button', {name: 'Review change'}).click();
  await expect(dialog).toBeVisible();
  const latest = await api('/p/default/api/note?path=desk/actions.md');
  await api('/p/default/api/note', {
    path: latest.path,
    revision: latest.revision,
    content: latest.content.replace('Check the allocation', 'Reviewed elsewhere')
  });
  await dialog.getByRole('button', {name: 'Save shared data'}).click();
  await expect(board.getByRole('status')).toHaveText(/conflict|changed|stale/i);
  await expect(board.getByLabel('New action')).toHaveValue('Retain this proposal');
  const preserved = await api('/p/default/api/note?path=desk/actions.md');
  expect(preserved.content).toContain('Reviewed elsewhere');
  expect(preserved.content).not.toContain('Retain this proposal');
  await page.getByRole('link', {name: 'Back to note'}).click();
  await expect(page.locator('#mode')).toBeVisible();
});

test('a pinned dashboard reads approved figures without offering publication', async ({page}) => {
  for (const name of ['publication.html', 'snapshot.md']) {
    const content = await readFile(new URL('../../docs/examples/artifacts/portfolio/' + name, import.meta.url), 'utf8');
    await api('/p/default/api/note', {path: name, content, revision: ''});
  }
  const current = await api('/p/default/api/note?path=publication.html');
  let datasets = 0;
  page.on('request', req => {
    if (req.url().endsWith('/api/view/data')) datasets++;
  });
  await login(page);
  await page.goto(origin + '/?project=default&note=publication.html&artifact=1&revision=' + current.revision);
  const publisher = page.frameLocator('iframe[title="HTML artifact"]').frameLocator('iframe[title="publication.html"]');
  await expect(publisher.getByText(/Illustrative figures/)).toBeVisible();
  await expect(publisher.getByRole('button', {name: 'Check latest figures'})).toBeHidden();
  expect(datasets).toBe(0);
  await expect(page.getByRole('link', {name: 'Back to note'})).toHaveAttribute('href', new RegExp(current.revision));
});
