# Using the shared artifacts

Open [Weekly delivery](weekly.html) or [Monthly delivery](monthly.html). Both dashboards embed the same [delivery chart](delivery-chart.html). Its bars show counts of completed deliveries by channel over the requested number of days. The chart labels its data source and shows when a live read completed. Press **Refresh** in Read mode for a new reading. Sample counts are illustrative.

In **New note**, choose **HTML artifact**. Give the note a title in its HTML source, then choose **Embed artifact** to insert the chart. Set the embed's `filters` attribute to `'{"days":7}'` or `'{"days":30}'`. Choose **Note link** for a link to a definition or another dashboard. Save and switch to Read to see the result. **Open in new tab** opens the whole dashboard. Add `show-link` to an embed if readers should also have a link to the original chart. **Context → References** lists references visible to you.

The example dataset expects an instance operation returning a JSON object with a `channels` array of `{label, count}` entries. An editor can use **Add dataset** to discover a permitted read-only operation and its arguments. Adapt the declaration, result mapping and units to the actual operation. Use the note URL to share the dashboard. Each reader needs access to the notebook holding the chart and permission to run its data operation.

Before changing a shared metric, inspect its references. If one dashboard needs a different time window, set the filter on that dashboard. Update the chart once when its definition changes for everyone.
