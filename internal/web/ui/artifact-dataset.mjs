import {dialogShell, openDialog} from './overlay.mjs';
import {element, field} from './dom.mjs';
import {post} from './request.mjs';
import {argumentFields} from './operation-arguments.mjs';

// Discovery and argument controls are the same ones used for data watches.
// Authoring only records the declaration. A reader runs it with their grants.
export async function openArtifactDataset(editor, current) {
  const dialog = dialogShell('Add a dataset');
  const name = element('input'),
    connection = element('select'),
    operation = element('select');
  const fields = element('div'),
    status = element('p'),
    insert = element('button', 'Insert dataset');
  status.setAttribute('role', 'status');
  dialog.append(
    field('Dataset name', name),
    field('Connection', connection),
    field('Read-only operation', operation),
    fields,
    status,
    insert
  );
  const active = () => dialog.open && current();
  dialog.addEventListener('close', () => dialog.remove(), {once: true});
  operation.disabled = true;
  insert.disabled = true;
  openDialog(dialog);
  const call = (tool, input = {}) => post('/integrations/actions/' + tool, input);
  let choices = [],
    args;
  operation.onchange = () => {
    const op = choices.find(item => item.name === operation.value);
    args = op && argumentFields(op.inputSchema);
    fields.replaceChildren(...(args ? [args.element] : []));
    insert.disabled = !args;
  };
  connection.onchange = async () => {
    const id = connection.value;
    choices = [];
    fields.replaceChildren();
    insert.disabled = true;
    operation.disabled = true;
    operation.replaceChildren(new Option('Choose an operation', ''));
    if (!id) return;
    status.textContent = 'Loading operations…';
    try {
      const found = await call('list_data_operations', {connection: id});
      if (!active() || connection.value !== id) return;
      choices = found.filter(op => op.readOnly);
      for (const op of choices) operation.append(new Option(op.name, op.name));
      operation.disabled = !choices.length;
      status.textContent = choices.length ? '' : 'No read-only operations available.';
    } catch (error) {
      if (active() && connection.value === id) status.textContent = error.message;
    }
  };
  insert.onclick = () => {
    if (!active() || !args) return;
    try {
      const key = name.value.trim();
      if (!key) throw Error('Enter a dataset name.');
      const op = choices.find(item => item.name === operation.value);
      const dataset = {
        name: key,
        connection: connection.value,
        operation: op.name,
        schemaHash: op.schemaHash,
        arguments: args.read()
      };
      const json = JSON.stringify(dataset, null, 2).replaceAll('<', '\\u003c');
      const source = editor.value;
      const position = source.search(/<\/body\s*>\s*(?:<\/html\s*>)?\s*$/i);
      const at = position < 0 ? source.length : position;
      editor.setRangeText(
        '\n<script type="application/json" data-fmn-dataset>\n' + json + '\n</script>\n',
        at,
        at,
        'end'
      );
      dialog.close();
      editor.focus();
    } catch (error) {
      status.textContent = error.message;
    }
  };
  try {
    const found = await call('list_data_connections');
    if (!active()) return;
    const choices = found.filter(item => !item.codeOnly);
    connection.replaceChildren(
      new Option('Choose a connection', ''),
      ...choices.map(item => new Option(item.label, item.id))
    );
    status.textContent = choices.length ? '' : 'No data connections available.';
  } catch (error) {
    if (active()) status.textContent = error.message;
  }
}
