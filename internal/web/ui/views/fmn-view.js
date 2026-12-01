// Loaded first in every view document. The view runs with an opaque origin and
// no network; this bridge is its only channel, to the app page holding its
// frame. That page answers a fixed list of read calls about the view's own
// notebook and sizes the frame to the height reported here.
(() => {
  const pending = new Map();
  const framed = parent !== window;
  const artifact = document.currentScript.hasAttribute('data-artifact');
  const channel = artifact && framed ? new MessageChannel() : null;
  let next = 0,
    height = 0;
  const send = message =>
    channel ? channel.port1.postMessage(message) : parent.postMessage({fmn: 1, ...message}, '*');
  function receive(data) {
    if (!data || !pending.has(data.id)) return;
    const {resolve, reject} = pending.get(data.id);
    pending.delete(data.id);
    if (data.ok) resolve(data.result);
    else reject(new Error(String(data.error || 'The view call failed')));
  }
  addEventListener('message', event => {
    if (!channel && event.source === parent && event.data?.fmn === 1) receive(event.data);
  });
  function call(name, args) {
    if (!framed) return Promise.reject(new Error('Open this view in its note to read notebook data.'));
    return new Promise((resolve, reject) => {
      const id = ++next;
      pending.set(id, {resolve, reject});
      send({id, call: name, args});
    });
  }
  // The browser tracks transient activation in each sandbox. A sibling may
  // keep DOM focus while a pointer activates a control in another frame.
  function userCall(name,args) {
    if (!navigator.userActivation.isActive) return Promise.reject(new Error('Choose a dashboard control first.'));
    return call(name,args);
  }
  function report() {
    const measured = Math.ceil(document.documentElement.getBoundingClientRect().height);
    if (framed && measured !== height) send({resize: (height = measured)});
  }
  if (channel) {
    parent.postMessage({artifactHello: true}, '*', [channel.port2]);
    const palette = document.createElement('style');
    document.head.prepend(palette);
    palette.sheet.insertRule(':where(html) {}');
    const variables = palette.sheet.cssRules[0].style;
    const slots = () => [...document.querySelectorAll('fmn-embed[src]')].slice(0, 24);
    let last = '',
      queued = false;
    function update() {
      queued = false;
      const boxes = slots().map(el => {
        const r = el.getBoundingClientRect();
        return r.width && r.height ? [r.x, r.y, r.width, r.height] : null;
      });
      const layout = {
        height: Math.ceil(document.documentElement.getBoundingClientRect().height),
        boxes
      };
      const key = JSON.stringify(layout);
      if (key !== last) {
        last = key;
        send(layout);
      }
    }
    function queue() {
      if (!queued) {
        queued = true;
        requestAnimationFrame(update);
      }
    }
    channel.port1.onmessage = ({data}) => {
      if (data?.route) document.dispatchEvent(new CustomEvent('fmn-routechange',{detail:data.route}));
      else if (data?.appearance) {
        document.documentElement.dataset.fmnTheme = data.appearance.theme;
        for (const [name, value] of Object.entries(data.appearance.tokens)) variables.setProperty('--fmn-' + name, value);
        document.dispatchEvent(new Event('fmn-appearancechange'));
      } else if (data?.fonts) {
        for (const {family, style, file} of data.fonts) {
          file.arrayBuffer().then(bytes => {
            document.fonts.add(new FontFace(family, bytes, {style, weight: '100 900'}));
          }).catch(() => {}); // The reader font stacks include local fallbacks.
        }
      } else if (Number.isInteger(data?.slot) && Number.isFinite(data.height)) {
        const el = slots()[data.slot];
        if (el) el.style.height = Math.min(4000, Math.max(48, data.height)) + 'px';
        queue();
      } else receive(data);
    };
    addEventListener('DOMContentLoaded', () => {
      for (const el of slots()) {
        el.style.display = 'block';
        el.style.minHeight = '80px';
      }
      const observer = new ResizeObserver(queue);
      observer.observe(document.documentElement);
      for (const el of slots()) observer.observe(el);
      new MutationObserver(queue).observe(document.body, {subtree:true,childList:true,attributes:true,attributeFilter:['hidden','class','style']});
      queue();
    });
    addEventListener('scroll', queue, true);
    addEventListener('resize', queue);
    document.addEventListener('click', event => {
      const a = event.target.closest?.('a[href]');
      if (!a || a.getAttribute('href').startsWith('#')) return;
      event.preventDefault();
      if (event.isTrusted) call('note.open', {href: a.getAttribute('href')}).catch(() => {});
    });
  } else if (framed) send({hello: true});
  if (!channel) new ResizeObserver(report).observe(document.documentElement);
  if (!channel) addEventListener('load', report);
  Object.defineProperty(window, 'fmn', {
    value: Object.freeze({
      ...(artifact
        ? {
            route: Object.freeze({current:()=>call('route.current',{}),go:(view,item='')=>userCall('route.go',{view,item})}),
            shared: Object.freeze({read:name=>call('shared.read',{name}),save:(name,revision,value)=>userCall('shared.save',{name,revision,value})}),
            files: Object.freeze({download:(name,text)=>userCall('file.download',{name,text})}),
            filters: () => call('artifact.filters', {}),
            data: Object.freeze({
              read: (name, filters = {}) => call('data.read', {name, filters})
            })
          }
        : {}),
      notes: Object.freeze({
        list: (folder = '') => call('notes.list', {folder}),
        read: path => call('notes.read', {path}),
        search: query => call('notes.search', {query})
      }),
      theme: () => call('view.theme', {})
    })
  });
})();
