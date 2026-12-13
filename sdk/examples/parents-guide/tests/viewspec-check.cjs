// A subset of Ether 0.4.0's plugin ViewSpec validator (internal/viewspec
// blocks.go, validate.go, cells.go and web/src/viewspec/registry.ts), ported
// for the block kinds, widgets and frames this plugin emits. It rejects
// anything outside that subset, so a new block kind fails here first.
'use strict';

const BLOCKS = {
  text: { req: ['kind', 'content'], opt: ['tone', 'when'] },
  widget: { req: ['kind', 'widget'], opt: ['props', 'when'] },
  heading: { req: ['kind', 'level', 'content'], opt: ['when'] },
  panel: { req: ['kind', 'title', 'blocks'], opt: ['iconKey', 'hint', 'when'] },
  'stat-tile': { req: ['kind', 'iconKey', 'accent', 'label', 'value'], opt: ['sub', 'tone', 'when'] },
  repeat: { req: ['kind', 'items', 'itemKey', 'blocks'], opt: ['unwrapped', 'empty', 'when'] },
  frame: { req: ['kind', 'frame', 'blocks'], opt: ['props', 'when'] },
  'summary-line': { req: ['kind', 'label', 'value'], opt: ['when'] },
  'page-header': { req: ['kind', 'title'], opt: ['description', 'back', 'actions', 'when'] },
};
const TONES = ['default', 'negative', 'positive', 'warning', 'muted', 'strong'];
const STAT_ICONS = ['activity', 'alert', 'check', 'clock', 'film', 'play', 'star', 'tv', 'users'];
const WIDGETS = {
  'ether.badge': { req: ['label'], opt: ['variant'] },
  'ether.actionButton': { req: ['label', 'action'], opt: ['params', 'variant'] },
};
const FRAMES = {
  'ether.tabs': { req: ['tabs'], opt: ['param'] },
  'ether.drawer': { req: ['title'], opt: ['openLabel'] },
  'ether.section': { req: [], opt: ['title', 'description'] },
};
const CLASS = ['className', 'bodyClassName', 'itemClassName', 'actionsClassName', 'headerClassName', 'fallbackClassName', 'labelClassName'];

const isRef = (v) => v && typeof v === 'object' && !Array.isArray(v) && Object.keys(v).length === 1 && typeof v.$ === 'string' && v.$.length >= 1 && v.$.length <= 200;

function validate(spec) {
  const errs = [];
  const err = (p, m) => errs.push(`${p}: ${m}`);
  (function noClass(v, p) {
    if (Array.isArray(v)) v.forEach((x, i) => noClass(x, `${p}[${i}]`));
    else if (v && typeof v === 'object') for (const [k, x] of Object.entries(v)) { if (CLASS.includes(k)) err(`${p}.${k}`, 'class fields are not allowed'); noClass(x, `${p}.${k}`); }
  })(spec, '');
  for (const k of Object.keys(spec)) if (!['specVersion', 'layout', 'header', 'body', 'route'].includes(k)) err(k, 'unknown page field');
  if (spec.specVersion !== 1) err('specVersion', 'must be 1');
  if (spec.layout && !['list', 'detail', 'bare'].includes(spec.layout)) err('layout', 'bad layout');
  if ((spec.header || []).length > 20) err('header', 'too many');
  if ((spec.body || []).length > 40) err('body', 'more than 40 top-level blocks');
  const value = (v, p) => { if (typeof v !== 'string' && !isRef(v)) err(p, 'must be a string or field reference'); };
  function block(b, p, depth) {
    if (depth > 6) return err(p, 'nesting deeper than 6');
    const shape = BLOCKS[b && b.kind];
    if (!shape) return err(p, `unknown or unsupported block kind ${b && b.kind}`);
    for (const k of shape.req) if (!(k in b)) err(`${p}.${k}`, 'is required');
    for (const k of Object.keys(b)) if (!shape.req.includes(k) && !shape.opt.includes(k)) err(`${p}.${k}`, 'unknown field');
    switch (b.kind) {
      case 'text': value(b.content, `${p}.content`); if (b.tone !== undefined && !isRef(b.tone) && !TONES.includes(b.tone)) err(`${p}.tone`, 'bad tone'); break;
      case 'heading': if (b.level !== 2 && b.level !== 3) err(`${p}.level`, 'must be 2 or 3'); value(b.content, `${p}.content`); break;
      case 'panel': value(b.title, `${p}.title`); break;
      case 'stat-tile': ['iconKey', 'accent', 'label', 'value'].forEach((k) => value(b[k], `${p}.${k}`)); if (typeof b.iconKey === 'string' && !STAT_ICONS.includes(b.iconKey)) err(`${p}.iconKey`, 'icon will not render'); break;
      case 'summary-line': value(b.label, `${p}.label`); if (!b.value || b.value.kind !== 'text' || !isRef(b.value.field)) err(`${p}.value`, 'must be a text cell with a field reference'); break;
      case 'page-header': value(b.title, `${p}.title`); if (b.description !== undefined) value(b.description, `${p}.description`); break;
      case 'repeat':
        if (!isRef(b.items)) err(`${p}.items`, 'must be a field reference');
        if (!isRef(b.itemKey)) err(`${p}.itemKey`, 'must be a field reference');
        if (b.empty) { for (const k of Object.keys(b.empty)) if (k !== 'text') err(`${p}.empty.${k}`, 'unknown'); value(b.empty.text, `${p}.empty.text`); }
        break;
      case 'widget': props(WIDGETS[b.widget], b.props || {}, `${p}.props`, `widget ${b.widget}`); break;
      case 'frame': props(FRAMES[b.frame], b.props || {}, `${p}.props`, `frame ${b.frame}`); break;
    }
    if (Array.isArray(b.blocks)) b.blocks.forEach((c, i) => block(c, `${p}.blocks[${i}]`, depth + 1));
    else if ('blocks' in b) err(`${p}.blocks`, 'must be an array');
  }
  function props(shape, pr, p, what) {
    if (!shape) return err(p, `unknown ${what}`);
    for (const k of shape.req) if (!(k in pr)) err(`${p}.${k}`, 'prop is required');
    for (const k of Object.keys(pr)) if (!shape.req.includes(k) && !shape.opt.includes(k)) err(`${p}.${k}`, 'unknown prop');
  }
  (spec.header || []).forEach((b, i) => block(b, `header[${i}]`, 1));
  (spec.body || []).forEach((b, i) => block(b, `body[${i}]`, 1));
  return errs;
}

// Resolve every field reference against the data, the way the console does,
// so a typo in a path shows up as an error instead of an empty panel.
function unresolvedRefs(spec, data) {
  const missing = [];
  const get = (scope, path) => path.split('.').reduce((o, k) => (o == null ? undefined : o[k]), scope);
  function walk(node, scope) {
    if (Array.isArray(node)) return node.forEach((n) => walk(n, scope));
    if (!node || typeof node !== 'object') return;
    if (node.kind === 'repeat') {
      const items = get(scope, node.items.$) ?? get(data, node.items.$);
      if (!Array.isArray(items)) { missing.push(node.items.$); return; }
      if (node.empty) walk(node.empty, scope);
      items.forEach((it) => walk(node.blocks, it));
      return;
    }
    for (const [k, v] of Object.entries(node)) {
      if (isRef(v)) { if (get(scope, v.$) === undefined && get(data, v.$) === undefined) missing.push(v.$); }
      else if (k !== 'items') walk(v, scope);
    }
  }
  walk(spec.body, data);
  return missing;
}

module.exports = { validate, unresolvedRefs };
