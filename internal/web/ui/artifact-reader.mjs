import {post, request, notebookPath} from './request.mjs';
import {citationTarget} from './editor.mjs';
import {isArtifact, isNote} from './artifact-path.mjs';
import {answerView} from './view-frames.mjs';
import {installShellFont, readerAppearance, readerFonts} from './artifact-appearance.mjs';
import {sharedArtifactData} from './artifact-records.mjs';
import {element} from './dom.mjs';

function newTabLink(href, label) {
  return element('a', label, {href, target: '_blank', rel: 'noopener noreferrer'});
}

function targetFor(project, path, href) {
  const target = citationTarget(path, href);
  if (!target || target.external || (!isNote(target.path) && !target.noteId)) throw Error('Choose a notebook note.');
  return {
    project: target.project || project,
    path: target.path,
    noteId: target.noteId || '',
    revision: target.revision || '',
    heading: target.hash || ''
  };
}

function draftPreview(root, source, privateDraft) {
  // Parse in an inert template. Only static text and familiar layout elements
  // enter the preview. No private URL or active element leaves this document.
  const template = document.createElement('template');
  template.innerHTML = source;
  const output = document.createDocumentFragment();
  const allowed = new Set(
    'article aside section header footer main div span p pre code h1 h2 h3 h4 h5 h6 strong em b i ul ol li table caption thead tbody tr th td blockquote hr br'.split(
      ' '
    )
  );
  const hidden = new Set(['script', 'style', 'template', 'noscript', 'title', 'iframe', 'object']);
  function copy(parent, into, depth) {
    if (depth > 64) return;
    for (const child of parent.childNodes) {
      if (child.nodeType === Node.TEXT_NODE) into.append(child.textContent);
      else if (allowed.has(child.localName)) {
        const el = document.createElement(child.localName);
        copy(child, el, depth + 1);
        into.append(el);
      } else if (child.nodeType === Node.ELEMENT_NODE && !hidden.has(child.localName)) {
        copy(child, into, depth + 1);
      }
    }
  }
  copy(template.content, output, 0);
  const message = document.createElement('p');
  message.textContent = (privateDraft ? 'Private preview' : 'Unsaved preview') + ' · Save to run scripts and load data.';
  root.replaceChildren(message, output);
}

// One trusted layout document owns all the sandboxed frames in this artifact.
// It can frame only this instance, independent of the surrounding reader's
// video policy. An embedded chart and its parent cannot read each other's DOM.
export function renderArtifact(root, {project, path, revision, source, noteURL, openNote, privateDraft = false, editable = false, standalone = false, authorityGeneration = 0}) {
  if (!revision) {
    draftPreview(root, source, privateDraft);
    return;
  }
  const refresh = document.createElement('button'),
    status = document.createElement('span');
  refresh.type = 'button';
  refresh.className = 'quiet';
  refresh.textContent = 'Refresh';
  status.setAttribute('role', 'status');
  status.className = 'note-view-status';
  const shell = document.createElement('iframe');
  shell.title = 'HTML artifact';
  shell.className = 'note-view-frame artifact-frame';
  shell.style.colorScheme = getComputedStyle(root).colorScheme;
  shell.srcdoc =
    "<!doctype html><meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; frame-src 'self'; base-uri 'none'; form-action 'none'\"><title>HTML artifact</title><body></body>";
  const frames = new Map(),
    states = new Set();
  let doc,
    top,
    appearance,
    onScreen = false,
    reviewing = false;
  const active = () => shell.isConnected && root.contains(shell);
  const visible = () => active() && onScreen && !document.hidden;
  const validPart = value => typeof value === 'string' && /^[A-Za-z0-9_-]{0,80}$/.test(value);
  function addressRoute() {
    const url = new URL(location.href);
    const view = url.searchParams.get('view') || '', item = url.searchParams.get('item') || '';
    return {view:validPart(view) ? view : '', item:validPart(item) ? item : ''};
  }
  let route = standalone ? addressRoute() : {view:'',item:''};
  function routeURL(base) {
    const url = new URL(base,location.origin);
    url.searchParams.set('artifact','1');
    for(const [key,value] of Object.entries(route)) {
      if(value)url.searchParams.set(key,value);else url.searchParams.delete(key);
    }
    return url;
  }
  function applyRoute(next) {
    route = next;
    if(!standalone)open.href = routeURL(noteURL);
    for(const state of states)if(state.project===project)state.port?.postMessage({route});
  }
  const restoreRoute = () => applyRoute(addressRoute());
  function remove(state) {
    if (!state || !states.delete(state)) return;
    state.controller.abort();
    state.port?.close();
    frames.delete(state.frame.contentWindow);
    for (const slot of state.slots) remove(slot.child);
    state.box.remove();
  }
  function load(note, container, ancestors, filters, resize, writable = editable) {
    if (!active()) return;
    const key = note.project + '/' + note.path;
    if (ancestors.includes(key) || ancestors.length >= 5 || states.size >= 24)
      throw Error('Embed cycle or dashboard size limit.');
    const box = doc.createElement('section'),
      frame = doc.createElement('iframe');
    Object.assign(box.style, {position: 'relative', overflow: 'hidden'});
    frame.title = note.title || note.path;
    frame.referrerPolicy = 'no-referrer';
    frame.setAttribute('sandbox', 'allow-scripts');
    Object.assign(frame.style, {
      display: 'block',
      border: '0',
      width: '100%',
      height: '80px'
    });
    if (!ancestors.length) frame.style.minHeight = 'var(--fmn-viewport-height, 0px)';
    const state = {
      project: note.project,
      path: note.path,
      revision: note.revision,
      box,
      frame,
      filters,
      resize,
      slots: [],
      bindings:new Map(),
      writable,
      authorityGeneration,
      calls: 0,
      windowStart: Date.now(),
      controller: new AbortController()
    };
    const parsed = document.createElement('template');
    parsed.innerHTML = note.content;
    for (const el of parsed.content.querySelectorAll('link[rel="fmn-data"][href][data-name]')) {
      const name=el.getAttribute('data-name');
      if (!name || state.bindings.has(name)) continue;
      const ref=citationTarget(note.path,el.getAttribute('href'));
      if(ref && !ref.external && (!ref.project || ref.project===note.project))
        state.bindings.set(name,{project:note.project,path:ref.path,noteId:ref.noteId||'',revision:ref.revision||'',write:el.hasAttribute('data-write')});
    }
    for (const el of [...parsed.content.querySelectorAll('fmn-embed[src]')].slice(0, 24)) {
      const slot = doc.createElement('section');
      Object.assign(slot.style, {
        position: 'absolute',
        overflow: 'hidden',
        display: 'none'
      });
      box.append(slot);
      state.slots.push({
        el: slot,
        src: el.getAttribute('src'),
        showLink: el.hasAttribute('show-link'),
        params: el.getAttribute('filters'),
        ancestors: [...ancestors, key]
      });
    }
    frame.src =
      notebookPath(note.project) + '/api/view?' + new URLSearchParams({path: note.path, revision: note.revision});
    box.prepend(frame);
    container.append(box);
    states.add(state);
    frames.set(frame.contentWindow, state);
    return state;
  }
  async function loadSlot(state, slot, index) {
    slot.loading = true;
    try {
      const ref = targetFor(state.project, state.path, slot.src);
      if (states.size >= 24 || slot.ancestors.length >= 5) throw Error('Dashboard embed limit reached.');
      const resolved = await post(notebookPath(state.project) + '/api/notebook-links/resolve', ref, {
        signal: state.controller.signal
      });
      if (!isArtifact(resolved.path)) throw Error('Choose an HTML artifact to embed.');
      const query = new URLSearchParams({
        path: resolved.path,
        revision: ref.revision || ''
      });
      const child = await request(notebookPath(resolved.project) + '/api/note?' + query, {
        signal: state.controller.signal
      });
      if (!states.has(state) || !active()) return;
      const open = slot.showLink ? newTabLink(resolved.url, 'Open original in new tab') : null;
      if (open) {
        open.style.color = 'var(--fmn-accent)';
        open.style.display = 'block';
        slot.el.append(open);
      }
      slot.child = load(
        {...child, project: resolved.project},
        slot.el,
        slot.ancestors,
        JSON.parse(slot.params || '{}'),
        height => {
          state.port?.postMessage({
            slot: index,
            height: height + (open?.offsetHeight || 0)
          });
        },
        state.writable && !ref.revision && resolved.project===project
      );
    } catch (error) {
      if (states.has(state)) slot.el.textContent = error.status === 403 ? 'Artifact unavailable.' : error.message;
    }
  }
  function layout(state, boxes) {
    if (!Array.isArray(boxes)) return;
    for (const [i, slot] of state.slots.entries()) {
      const rect = boxes[i];
      if (!Array.isArray(rect) || rect.length !== 4 || !rect.every(Number.isFinite)) {
        slot.el.style.display = 'none';
        continue;
      }
      const [x, y, w, h] = rect;
      Object.assign(slot.el.style, {
        display: 'block',
        left: x + 'px',
        top: y + 'px',
        width: Math.max(0, Math.min(w, state.frame.clientWidth)) + 'px',
        height: Math.max(0, Math.min(h, 4000)) + 'px'
      });
      if (!slot.loading) loadSlot(state, slot, i);
    }
  }
  async function call(state, name, args) {
    if (name === 'route.current') return state.project===project ? route : {view:'',item:''};
    if (name === 'route.go') {
      if (state.project!==project || !state.frame.getClientRects().length || !navigator.userActivation.isActive || !validPart(args.view) || !validPart(args.item))
        throw Error('Choose a dashboard section.');
      if(args.view!==route.view || args.item!==route.item) {
        applyRoute({view:args.view,item:args.item});
        if(standalone)history.pushState(null,'',routeURL(location.href));
      }
      return route;
    }
    if (name === 'shared.read') return sharedArtifactData(state,state.bindings.get(args.name),args,false,state.writable);
    if (name === 'shared.save') {
      if (reviewing || !state.frame.getClientRects().length || !visible()) throw Error('Select the change to review it.');
      reviewing = true;
      try { return await sharedArtifactData(state,state.bindings.get(args.name),args,true,state.writable); }
      finally { reviewing = false; }
    }
    if (name === 'file.download') {
      if (!state.frame.getClientRects().length || !navigator.userActivation.isActive || !/^[a-z0-9_-]{1,80}\.(csv|json)$/i.test(args.name) ||
          typeof args.text!=='string' || args.text.length>2*1024*1024) throw Error('Choose a CSV or JSON file to download.');
      const url=URL.createObjectURL(new Blob([args.text],{type:'application/octet-stream'}));
      const link=element('a',undefined,{href:url,download:args.name});
      link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
      return true;
    }
    if (name === 'artifact.filters') return state.filters;
    if (name === 'data.read') {
      if (!visible()) throw Error('Open this chart to refresh data.');
      const result = await post(
        notebookPath(state.project) + '/api/view/data',
        {
          path: state.path,
          revision: state.revision,
          name: args.name,
          embedFilters: state.filters,
          filters: args.filters
        },
        {signal: state.controller.signal}
      );
      status.textContent =
        ' · Updated ' +
        new Date(result.receipt.time).toLocaleString() +
        (result.receipt.complete ? '' : ' · Partial results');
      return result;
    }
    if (name === 'note.open') {
      if (!navigator.userActivation.isActive) throw Error('Select a note link to open it.');
      await openNote(targetFor(state.project, state.path, args.href));
      return true;
    }
    return answerView(state, name, args);
  }
  function connect(event) {
    const state = frames.get(event.source);
    if (!state || !event.data?.artifactHello || event.ports.length !== 1) return;
    if (state.port) {
      remove(state);
      return;
    }
    const port = (state.port = event.ports[0]);
    port.postMessage({appearance});
    readerFonts().then(fonts => {
      if (active() && states.has(state)) port.postMessage({fonts});
    });
    port.onmessage = async ({data}) => {
      if (!active() || !states.has(state) || !data) return;
      if (Number.isFinite(data.height)) {
        const h = Math.max(48, Math.min(4000, Math.ceil(data.height)));
        // Keep a viewport-sized page responsive when the reader gets shorter.
        // Its min-height already provides this space.
        const floor = state === top ? parseFloat(appearance.tokens['viewport-height']) : 0;
        state.frame.style.height = (h <= floor + 1 ? 48 : h) + 'px';
        state.resize?.(h);
        layout(state, data.boxes);
        return;
      }
      if (!Number.isInteger(data.id) || typeof data.call !== 'string') return;
      if (Date.now() - state.windowStart >= 60000) {
        state.windowStart = Date.now();
        state.calls = 0;
      }
      try {
        if (++state.calls > 120) throw Error('Too many calls; wait a minute and try again.');
        const result = await call(state, data.call, data.args || {});
        if (active() && states.has(state)) port.postMessage({id: data.id, ok: true, result});
      } catch (error) {
        const message = error.status === 403 ? 'Data access required.' : error.message;
        if (active() && states.has(state)) {
          status.textContent = message;
          port.postMessage({id: data.id, ok: false, error: message});
        }
      }
    };
  }
  const reload = () => {
    if (!active() || !doc) return;
    remove(top);
    status.textContent = '';
    top = load({project, path, revision, content: source}, doc.body, [], {});
  };
  const intersection = new IntersectionObserver(entries => {
    onScreen = entries.some(entry => entry.isIntersecting);
    if (visible() && doc && !top) reload();
  });
  shell.onload = () => {
    if (!active()) return;
    doc = shell.contentDocument;
    doc.body.style.margin = '0';
    const applyAppearance = () => {
      const next = readerAppearance(root, bar);
      if (JSON.stringify(next) === JSON.stringify(appearance)) return;
      appearance = next;
      const {tokens} = appearance;
      shell.style.colorScheme = tokens['color-scheme'];
      doc.documentElement.style.colorScheme = tokens['color-scheme'];
      doc.body.style.backgroundColor = tokens.surface;
      doc.body.style.color = tokens.text;
      doc.body.style.font = '14px/1.5 ' + tokens['ui-font'];
      doc.body.style.setProperty('--fmn-accent', tokens.accent);
      if (tokens['viewport-height']) doc.body.style.setProperty('--fmn-viewport-height', tokens['viewport-height']);
      for (const state of states) state.port?.postMessage({appearance});
    };
    applyAppearance();
    if(standalone)window.addEventListener("popstate",restoreRoute);
    installShellFont(doc).catch(() => {}); // The chrome can use its system sans fallback.
    const preferences = new MutationObserver(applyAppearance);
    preferences.observe(document.documentElement, {attributes: true, attributeFilter: ['data-theme', 'data-reading-font', 'style']});
    preferences.observe(document.body, {attributes: true, attributeFilter: ['class', 'style']});
    shell.contentWindow.addEventListener('message', connect);
    const observer = new ResizeObserver(() => {
      applyAppearance();
      shell.style.height = Math.max(60, doc.body.scrollHeight) + 'px';
    });
    observer.observe(doc.body);
    observer.observe(bar);
    window.addEventListener('resize', applyAppearance);
    intersection.observe(shell);
    shell.contentWindow.addEventListener('pagehide', () => {
      window.removeEventListener('resize', applyAppearance);
      window.removeEventListener('popstate',restoreRoute);
      preferences.disconnect();
      intersection.disconnect();
      observer.disconnect();
      remove(top);
    }, {once: true});
  };
  refresh.onclick = reload;
  const bar = document.createElement('div');
  bar.className = 'note-view-bar';
  const open = standalone ? element('a','Back to note',{href:noteURL}) : newTabLink(routeURL(noteURL), 'Open in new tab');
  open.className = 'button quiet';
  bar.append(refresh, status, open);
  root.replaceChildren(bar, shell);
}
