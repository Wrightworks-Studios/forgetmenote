import {expect} from '@playwright/test';
import {api, login, origin} from './editor-fixture.mjs';

export async function checkArtifactAppearance({page}) {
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
      '<title>Report</title><h1>Report</h1><a href="appearance-chart.html">Chart</a><fmn-embed src="appearance-chart.html" show-link></fmn-embed>'
  });
  await page.emulateMedia({colorScheme: 'light'});
  await login(page);
  await page.goto(origin + '/?project=default&note=appearance.html');
  const shell = page.frameLocator('iframe[title="HTML artifact"]');
  const report = shell.frameLocator('iframe[title="appearance.html"]');
  const chart = shell.frameLocator('iframe[title="Plot"]');
  const open = shell.getByRole('link', {name: 'Open original in new tab'});
  await expect(open).toBeVisible();
  async function openAppearance() {
    await page.locator('#account-actions-toggle').click();
    await page.locator('#account-open').click();
  }
  for (const [theme, scheme] of [
    ['dark', 'dark'],
    ['parchment', 'light'],
    ['light', 'light']
  ]) {
    await openAppearance();
    await page.locator('#reading-font').selectOption('onest');
    await page.locator('#font-size').selectOption('22px');
    await page.locator('#theme input[value=' + theme + ']').check();
    await page.keyboard.press('Escape');
    await expect(open).toBeVisible();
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
  await openAppearance();
  await page.locator('#reading-font').selectOption('serif');
  await page.locator('#theme input[value=system]').check();
  await page.keyboard.press('Escape');
  await expect(open).toBeVisible();
  await page.emulateMedia({colorScheme: 'dark'});
  await expect(chart.locator('output')).toHaveText('dark');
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
}
