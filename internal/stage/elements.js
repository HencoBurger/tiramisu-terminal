// Lists what is in view on the page: controls, and text that isn't in one.
// Coordinates are those of the stage's screen.
(() => {
  const max = 200, out = [];
  let more = 0;
  const zoom = devicePixelRatio;
  const left = screenX + (outerWidth - innerWidth * zoom) / 2;
  const top = screenY + outerHeight - innerHeight * zoom;
  const clean = (s, n = 100) => {
    s = (s || '').replace(/\s+/g, ' ').trim();
    return s.length > n ? s.slice(0, n) + '…' : s;
  };
  const roles = 'button,link,checkbox,radio,switch,tab,menuitem,menuitemcheckbox,menuitemradio,option,combobox,textbox,searchbox,slider,spinbutton,treeitem'.split(',');
  const roleOf = el => {
    const role = el.getAttribute('role');
    if (role && roles.includes(role)) return role;
    switch (el.localName) {
      case 'a': return el.hasAttribute('href') ? 'link' : '';
      case 'button': case 'summary': return 'button';
      case 'select': return 'select';
      case 'textarea': return 'textbox';
      case 'input': {
        const t = el.type;
        if (t === 'hidden') return '';
        if (['button', 'submit', 'reset', 'image'].includes(t)) return 'button';
        return ['text', 'search'].includes(t) ? 'textbox' : ['checkbox', 'radio'].includes(t) ? t : t + ' input';
      }
    }
    if (el.isContentEditable && !(el.parentElement && el.parentElement.isContentEditable)) return 'textbox';
    // Something made clickable by a script shows it by its cursor, if at all.
    if (el.hasAttribute('onclick') || el.tabIndex >= 0 && el.hasAttribute('tabindex')) return 'clickable';
    const pointer = e => e && e.nodeType === 1 && e.ownerDocument.defaultView.getComputedStyle(e).cursor === 'pointer';
    return pointer(el) && !pointer(el.parentElement) ? 'clickable' : '';
  };
  const nameOf = el => {
    const root = el.getRootNode();
    const by = (el.getAttribute('aria-labelledby') || '').split(/\s+/).filter(Boolean)
      .map(id => root.getElementById && root.getElementById(id)).filter(Boolean).map(e => e.textContent).join(' ');
    const img = el.querySelector && el.querySelector('img[alt],svg title');
    const field = ['input', 'select', 'textarea'].includes(el.localName);
    return clean(by || el.getAttribute('aria-label') ||
      el.labels && [...el.labels].map(l => l.innerText).join(' ') ||
      field && ['submit', 'button', 'reset'].includes(el.type) && el.value ||
      !field && el.innerText || el.getAttribute('placeholder') || el.getAttribute('alt') ||
      el.getAttribute('title') || img && (img.getAttribute('alt') || img.textContent) || field && el.name);
  };
  const stateOf = (el, role) => {
    const s = [];
    if (el.localName === 'select') s.push('value ' + JSON.stringify(clean([...el.selectedOptions].map(o => o.text).join(', '))));
    else if (el.type === 'password') s.push(el.value ? 'filled in' : 'empty');
    else if (role === 'checkbox' || role === 'radio' || role === 'switch') {
      s.push((el.checked ?? el.getAttribute('aria-checked') === 'true') ? 'checked' : 'not checked');
    } else if (el.localName === 'textarea' || el.localName === 'input' && role !== 'button') {
      s.push(el.value ? 'value ' + JSON.stringify(clean(el.value)) : 'empty');
    }
    if (el.disabled || el.getAttribute('aria-disabled') === 'true') s.push('disabled');
    if (el.getAttribute('aria-expanded')) s.push(el.getAttribute('aria-expanded') === 'true' ? 'expanded' : 'collapsed');
    if (el.getAttribute('aria-selected') === 'true') s.push('selected');
    if (el.matches(':user-invalid') || el.getAttribute('aria-invalid') === 'true') {
      s.push('invalid' + (el.validationMessage ? ' ' + JSON.stringify(clean(el.validationMessage)) : ''));
    }
    if (el.getRootNode().activeElement === el) s.push('focused');
    return s;
  };
  const add = (kind, name, x, y, state) => {
    if (out.length >= max) { more++; return; }
    out.push(`- ${kind} ${JSON.stringify(name)} (${Math.round(left + x * zoom)},${Math.round(top + y * zoom)})` +
      (state.length ? ' ' + state.join(', ') : ''));
  };
  // place is the middle of the part of a box that is in view, or null.
  const place = (r, view) => {
    const x1 = Math.max(r.left + view.x, view.x1), x2 = Math.min(r.right + view.x, view.x2);
    const y1 = Math.max(r.top + view.y, view.y1), y2 = Math.min(r.bottom + view.y, view.y2);
    return x2 - x1 < 2 || y2 - y1 < 2 ? null : { x: (x1 + x2) / 2, y: (y1 + y2) / 2 };
  };
  // onTop reports whether a click at p would reach el.
  const onTop = (el, p, view) => {
    let hit = view.doc.elementFromPoint(p.x - view.x, p.y - view.y);
    while (hit && hit.shadowRoot) {
      const inner = hit.shadowRoot.elementFromPoint(p.x - view.x, p.y - view.y);
      if (!inner || inner === hit) break;
      hit = inner;
    }
    for (let e = hit; e; e = e.parentNode || e.host) if (e === el) return true;
    return !!hit && (el.contains(hit) || !!el.labels && [...el.labels].some(l => l.contains(hit)));
  };
  const walk = (node, view, inControl) => {
    for (const el of node.children) {
      if (['script', 'style', 'noscript', 'template', 'head'].includes(el.localName)) continue;
      const css = view.win.getComputedStyle(el);
      if (css.display === 'none') continue;
      const shown = css.visibility === 'visible' && +css.opacity > 0;
      const box = el.getBoundingClientRect();
      if (el.localName === 'iframe') {
        const p = shown && place(box, view);
        if (!p) continue;
        let doc = null;
        try { doc = el.contentDocument; } catch { }
        if (!doc || !doc.documentElement) {
          add('frame', clean(el.title || el.src), p.x, p.y, ['from another site, contents not listed']);
          continue;
        }
        const x = view.x + box.left + el.clientLeft, y = view.y + box.top + el.clientTop;
        walk(doc, {
          win: el.contentWindow, doc, x, y, x1: Math.max(view.x1, x), y1: Math.max(view.y1, y),
          x2: Math.min(view.x2, x + el.clientWidth), y2: Math.min(view.y2, y + el.clientHeight),
        }, false);
        continue;
      }
      const role = shown || el.localName === 'input' ? roleOf(el) : '';
      let control = inControl;
      if (role && !(inControl && role === 'clickable')) {
        // Styled checkboxes are often invisible, with only their label to click.
        let p = shown && place(box, view);
        if ((!p || !onTop(el, p, view)) && el.labels) {
          for (const l of el.labels) {
            const q = place(l.getBoundingClientRect(), view);
            if (q && onTop(l, q, view)) { p = q; break; }
          }
        }
        if (p) {
          const state = stateOf(el, role);
          if (!onTop(el, p, view)) state.push('covered');
          add(role, nameOf(el), p.x, p.y, state);
          control = true;
        }
      } else if (shown && !inControl) {
        const range = view.doc.createRange();
        const texts = [...el.childNodes].filter(n => n.nodeType === 3 && n.data.trim());
        if (texts.length) {
          range.setStartBefore(texts[0]);
          range.setEndAfter(texts[texts.length - 1]);
          const p = place(range.getBoundingClientRect(), view);
          if (p && onTop(el, p, view)) {
            add(/^h[1-6]$/.test(el.localName) ? 'heading' : 'text', clean(texts.map(t => t.data).join(' '), 200), p.x, p.y, []);
          }
        } else if (el.localName === 'img' && el.alt) {
          const p = place(box, view);
          if (p && onTop(el, p, view)) add('image', clean(el.alt), p.x, p.y, el.complete && !el.naturalWidth ? ['did not load'] : []);
        }
      }
      if (el.shadowRoot) walk(el.shadowRoot, view, control);
      if (el.localName !== 'select' && el.localName !== 'svg') walk(el, view, control);
    }
  };
  walk(document, { win: window, doc: document, x: 0, y: 0, x1: 0, y1: 0, x2: innerWidth, y2: innerHeight }, false);
  if (more) out.push(`… and ${more} more`);
  const page = document.scrollingElement;
  if (page) {
    const above = Math.round(page.scrollTop), below = Math.round(page.scrollHeight - page.clientHeight - page.scrollTop);
    if (above > 1 || below > 1) out.push(`The page goes on: ${above} px above and ${Math.max(below, 0)} px below what is in view.`);
  }
  return out.join('\n');
})()
