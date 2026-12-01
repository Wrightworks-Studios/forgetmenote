# HTML artifact notes

## Implementation and release plan

1. Support complete HTML documents as ordinary versioned notes. Keep note identity, revision conflicts, browsing, search, moves, Trash, history and export under the existing notebook owners. Keep uploaded and archived HTML separate.
2. Offer HTML source editing and preview in the notebook editor. Run saved documents in the existing isolated view environment, with a normal notebook URL and private draft handling.
3. Resolve declared read-only datasets from the saved artifact revision. Execute with the viewer's connection grants, constrained parameters, budgets and receipts. Load referenced notes and datasets when a dashboard opens and when its reader presses Refresh.
4. Link notes and embed reusable charts by stable reference. Resolve references with the reader's permissions, isolate each chart, bound recursion and support pinned revisions. Report visible uses of a chart before changing shared behavior.
5. Teach both companion clients and built-in chat to discover, inspect and reuse existing artifacts. Prefer filters for dashboard-specific changes. Extract genuinely repeated charts using guarded grouped edits. Preserve the chat mode, notebook scope and approval rules.
6. Verify lifecycle, concurrent edit conflicts, independent restore, sandboxing, connector revocation, chart reuse and restricted readers. Use synthetic fixtures in the repository, the full release gate and the normal release branch sequence.
7. After production verification, check membership of the destination notebook and seed its shared Artifacts folder with a start guide, a reusable chart and two dashboards using different filters. Verify with an ordinary reader and retain labeled sample data for readers without a connector grant. Instance-specific content belongs in the destination notebook.

## Author an artifact

Choose **New note → HTML artifact** to edit a complete HTML document. The browser keeps unsaved source on the device and previews HTML and CSS while editing. Save the note and open Read to run its scripts in the same isolated environment used by Markdown view blocks. Inline styles, JavaScript and local drawing APIs work. Put a title and description in the document so colleagues and agents can find it. The editor supplies a stable `fmn-id` for new notes.

### Match the reader’s appearance

Plain HTML follows the current reader theme, reading font and text size, including in embedded charts. The display updates when a reader changes appearance. Your own CSS takes precedence over the defaults. You can give a dashboard its own layout and use these variables for the parts that should match the notebook.

The main HTML note spans the available reader pane, including in Focus mode. Use ordinary responsive CSS for a dashboard grid or set a `max-width` on individual sections for comfortable reading. A map or canvas can use `min-height: var(--fmn-viewport-height, 100vh)` to fill the space beneath the reader controls. Embedded charts take the width their dashboard gives them.

| Purpose | CSS variables |
| --- | --- |
| Page and reading surface | `--fmn-bg`, `--fmn-surface` |
| Text, secondary labels, links and outlines | `--fmn-text`, `--fmn-muted`, `--fmn-accent`, `--fmn-border` |
| Fonts and reading size | `--fmn-reading-font`, `--fmn-ui-font`, `--fmn-brand-font`, `--fmn-reading-size` |

```css
.chart-label { color: var(--fmn-muted); font-family: var(--fmn-ui-font); }
.chart-bar { fill: var(--fmn-accent); }
```

Theme-specific artwork can select the root by its `data-fmn-theme` value (`light`, `dark` or `parchment`). CSS and SVG update automatically. Canvas charts can listen for `fmn-appearancechange` on `document` and read the current colors with `getComputedStyle` when they redraw.

### Link notes and read datasets

**Note link** and **Embed artifact** insert notebook links, including stable identities when available. Relative note paths also work. An embed's optional `filters` JSON supplies values to its chart. A link with a revision shows that version of the chart's source. Each chart reads live data as the person viewing it. Directly linking a child does the same access check as opening it in a dashboard.

The saved artifact’s **Open in new tab** action opens a full-width reader with a link back to the note. Embeds display their content without a link by default. To give readers a separate link to an embedded chart, add `show-link` to that embed, for example `<fmn-embed src="chart.html" show-link></fmn-embed>`. Its **Open original in new tab** link opens the chart and preserves any pinned revision.

**Add dataset** inserts an inert JSON declaration based on the reader's available read-only operations. This declaration belongs to the saved revision. Use the actual operation name, schema and metric definition from discovery. The chart reads its named dataset and can handle a denied, empty or partial result in its own UI.

```html
<script type="application/json" data-fmn-dataset>
{"name":"delivery","connection":"example-metrics","operation":"delivery_by_channel",
 "arguments":{"days":{"$filter":"days"}},"filters":{"days":[7,30]}}
</script>
```

`await fmn.data.read("delivery")` returns `{data, receipt}`. The first allowed choice is the default. Each filter replaces an entire JSON argument value. A chart can select an allowed choice explicitly with `fmn.data.read("delivery", {days: 30})`. Use `await fmn.filters()` for the embed's presentation settings. Each dataset receives only the embed choices it declares. Explicit filters passed to a read must belong to that dataset. Pass a fixed SQL statement and bind parameters through the connection's actual argument schema. Keep credentials and private result rows out of notebook revisions.

Use `fmn.notes.list(folder)`, `fmn.notes.read(path)`, `fmn.notes.search(query)` and `fmn.theme()` as in Markdown views. Opening a dashboard loads the displayed revision, its referenced notes and its datasets. Press **Refresh** in Read mode to read them again. Unpinned embeds pick up edits on refresh, and pinned embeds keep their source revision. Rely on this control for subsequent reads. Embedding is limited to five levels and 24 running frames per dashboard.

The [starter folder](examples/artifacts/Start-here.md) contains a guide, a reusable chart and weekly and monthly dashboards. Copy all four notes into one ordinary shared notebook folder after the instance is running this release. Confirm the intended employee group, check that existing notes will be preserved, and use the destination's actual read-only operation for live data. Verify both the live display and the labeled sample fallback with ordinary readers.

### Build a multi-view dashboard

Open a saved artifact in a new tab for a full-width reader. **Back to note** returns to its notebook. A bookmarked link preserves the root note, its optional revision, and the selected view and item. In the notebook reader the same controls switch sections in place.

Use `await fmn.route.current()` for the initial `{view,item}`. Handle `fmn-routechange` on `document` to redraw when either changes. A button in the root or a same-notebook embed can call `fmn.route.go('partners','north')` in its click handler. Both strings accept up to 80 ASCII letters, digits, underscores or hyphens. Use an empty item for a directory. Keep confidential text out of URLs. Declare the embed slots in the saved HTML and toggle their containing sections with `hidden`. Each child can also run independently with an empty route.

### Share approved figures and working records

For a figure everyone in the notebook may see, use an ordinary Markdown note containing one fenced block opened with **three backticks followed by `json fmn-data`**. Inside the block put a JSON value. An artifact references it with `<link rel="fmn-data" data-name="metrics" href="snapshot.md">`. Relative paths and same-notebook identity links work. Read it with `const {value,revision,editable} = await fmn.shared.read('metrics')`. Readers use their notebook access. A regular reader refresh reloads committed data.

Use a separate data note for working records. To offer edits, add `data-write` to the relevant binding. An editor's button calls `fmn.shared.save(name, revision, proposedValue)`. The notebook shows the destination and the exact current and proposed JSON before saving one version. Pinned artifacts and pinned data bindings are read-only. Keep the user's input on cancel or conflict. Reread and reconcile a conflict before submitting again.

To publish figures, an editor prepares a candidate with a declared, authorized read-only dataset. Validate complete receipts, periods, distinct IDs and reconciled totals. Keep the candidate local and enable a separate review button only when all checks pass. Publish the approved figures and receipts in the same JSON value. Everyone who can read that notebook can see the published data and history. Keep private rows and credentials out of it.

The [portfolio example](examples/artifacts/portfolio/index.html) runs with the six sibling files in one notebook folder. It shows a shareable partner selection, a separately versioned workboard, and a publisher for an example operation. The supplied figures are synthetic. Bind the publication view to the instance's actual operation before checking new figures. For a user-requested export, call `fmn.files.download('partners.csv', csvText)` or use a JSON filename from a click handler.

### Preview while editing

Use **Source**, **Side by side** or **Preview** in the HTML editor. The HTML insertion menu wraps the selection or selects a placeholder. Side by side shows source on smaller screens. Preview updates HTML and CSS as you type. **Run preview** executes local draft scripts in an isolated frame with local navigation and optional example figures. Put a sample before the first script that reads it, for example `<script type="application/json" data-fmn-preview>{"shared":{"metrics":{"total":42}},"datasets":{"delivery":{"rows":[]}}}</script>`. Sample shared notes have `editable: false`, and sample dataset receipts have `verification: "preview"`. Use a saved artifact to verify embeds, real data and shared changes.

### Port an existing artifact or Page

Use the [artifact porting skill](../plugins/forgetmenote/skills/port-artifact/SKILL.md) for a Claude artifact or ChatGPT Page. Both companion packages include it. It covers capturing the authored source, replacing host integrations and comparing the saved result with the original in a browser.
