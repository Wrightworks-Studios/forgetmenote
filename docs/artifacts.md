# HTML artifact notes

## Implementation and release plan

1. Support complete HTML documents as ordinary versioned notes. Keep note identity, revision conflicts, browsing, search, moves, Trash, history and export under the existing notebook owners. Keep uploaded and archived HTML separate.
2. Offer HTML source editing and preview in the notebook editor. Run saved documents in the existing isolated view environment, with a normal notebook URL and private draft handling.
3. Resolve declared read-only datasets from the saved artifact revision. Execute with the viewer's connection grants, constrained parameters, budgets and receipts. Support refresh on open, on demand and at bounded intervals while visible. Follow referenced notes as they change.
4. Link notes and embed reusable charts by stable reference. Resolve references with the reader's permissions, isolate each chart, bound recursion and support pinned revisions. Report visible uses of a chart before changing shared behavior.
5. Teach both companion clients and built-in chat to discover, inspect and reuse existing artifacts. Prefer filters for dashboard-specific changes. Extract genuinely repeated charts using guarded grouped edits. Preserve the chat mode, notebook scope and approval rules.
6. Verify lifecycle, concurrent edit conflicts, independent restore, sandboxing, connector revocation, chart reuse and restricted readers. Use synthetic fixtures in the repository, the full release gate and the normal release branch sequence.
7. After production verification, check membership of the destination notebook and seed its shared Artifacts folder with a start guide, a reusable chart and two dashboards using different filters. Verify with an ordinary reader and retain labeled sample data for readers without a connector grant. Instance-specific content belongs in the destination notebook.
