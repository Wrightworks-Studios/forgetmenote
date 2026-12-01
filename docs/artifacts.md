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

Choose **New note → HTML artifact** to edit a complete HTML document. The browser keeps unsaved source on the device and can preview static text. Save the note and open Read to run its scripts in the same isolated environment used by Markdown view blocks. Inline styles, JavaScript and local drawing APIs work. Put a title and description in the document so colleagues and agents can find it. The editor supplies a stable `fmn-id` for new notes.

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

The saved artifact’s **Open in new tab** action opens the whole note in the notebook reader. Embeds display their content without a link by default. To give readers a separate link to an embedded chart, add `show-link` to that embed, for example `<fmn-embed src="chart.html" show-link></fmn-embed>`. Its **Open original in new tab** link opens the chart and preserves any pinned revision.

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
