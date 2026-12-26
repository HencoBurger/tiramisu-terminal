// Monaco side of the Rust <-> editor bridge. Rust boots this module through a
// Dioxus eval (src/bridge.js), passes a `send` callback for events, and feeds
// commands into handle(). Rust owns the files on disk; this side owns one
// Monaco model per open file plus its saved/dirty state.
import * as monaco from 'monaco-editor';
import EditorWorker from 'monaco-editor/editor/editor.worker?worker';
import JsonWorker from 'monaco-editor/language/json/json.worker?worker';
import CssWorker from 'monaco-editor/language/css/css.worker?worker';
import HtmlWorker from 'monaco-editor/language/html/html.worker?worker';
import TsWorker from 'monaco-editor/language/typescript/ts.worker?worker';

let send = () => {};
let editor = null;
let current = null;
const models = new Map(); // path -> { model, saved: altVersionId, dirty }
const workers = {}; // label -> 'starting' | 'running' | 'failed: …'

function workerFor(label) {
  if (label === 'json') return JsonWorker;
  if (label === 'css' || label === 'scss' || label === 'less') return CssWorker;
  if (label === 'html' || label === 'handlebars' || label === 'razor') return HtmlWorker;
  if (label === 'typescript' || label === 'javascript') return TsWorker;
  return EditorWorker;
}

function setWorker(label, state) {
  workers[label] = state;
  send({ type: 'worker', label, state });
}

self.MonacoEnvironment = {
  getWorker(_id, label) {
    setWorker(label, 'starting');
    let w;
    try {
      w = new (workerFor(label))();
    } catch (e) {
      setWorker(label, `failed: ${e}`);
      throw e;
    }
    w.addEventListener('message', () => workers[label] !== 'running' && setWorker(label, 'running'));
    w.addEventListener('error', (e) => setWorker(label, `failed: ${e.message || 'load error'}`));
    return w;
  },
};

export function connect(fn) {
  send = fn;
}

export function mount(el) {
  editor = monaco.editor.create(el, {
    theme: 'vs-dark',
    automaticLayout: true,
    fontSize: 14,
  });
  editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, save);
  editor.onDidChangeCursorPosition((e) =>
    send({ type: 'cursor', line: e.position.lineNumber, col: e.position.column }),
  );
}

export function diagnostics() {
  return {
    secureContext: window.isSecureContext,
    clipboardApi: !!(navigator.clipboard && navigator.clipboard.readText),
    origin: location.origin,
  };
}

function reportDirty(path) {
  const entry = models.get(path);
  const dirty = entry.model.getAlternativeVersionId() !== entry.saved;
  if (dirty !== entry.dirty) {
    entry.dirty = dirty;
    send({ type: 'dirty', path, dirty });
  }
}

function open(path, content) {
  let entry = models.get(path);
  if (!entry) {
    // Language comes from the file extension via the URI.
    const model = monaco.editor.createModel(content, undefined, monaco.Uri.file(path));
    entry = { model, saved: model.getAlternativeVersionId(), dirty: false };
    model.onDidChangeContent(() => reportDirty(path));
    models.set(path, entry);
  }
  editor.setModel(entry.model);
  current = path;
  editor.focus();
  send({ type: 'opened', path, language: entry.model.getLanguageId() });
}

function save() {
  const entry = models.get(current);
  if (!entry) return;
  send({
    type: 'save',
    path: current,
    content: entry.model.getValue(),
    version: entry.model.getAlternativeVersionId(),
  });
}

export function handle(cmd) {
  switch (cmd.cmd) {
    case 'open':
      open(cmd.path, cmd.content);
      break;
    case 'saved': {
      const entry = models.get(cmd.path);
      if (entry) {
        entry.saved = cmd.version;
        reportDirty(cmd.path);
      }
      break;
    }
    case 'goto':
      editor.revealLineInCenter(cmd.line);
      editor.setPosition({ lineNumber: cmd.line, column: 1 });
      editor.focus();
      break;
    case 'selftest':
      selftest(cmd).catch((e) => send({ type: 'selftest', name: 'crashed', ok: false, detail: String(e) }));
      break;
  }
}

// --- self-test (TIRAMISU_SELFTEST=1): exercises the plumbing without a human.

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function waitFor(pred, ms) {
  for (let t = 0; t < ms; t += 100) {
    if (pred()) return true;
    await sleep(100);
  }
  return pred();
}

function report(name, ok, detail = '') {
  send({ type: 'selftest', name, ok, detail });
}

async function selftest({ files }) {
  // Language-service workers prove themselves by producing diagnostics
  // (markers), which are computed inside the worker.
  for (const [name, label] of [['json', 'json'], ['ts', 'typescript']]) {
    open(files[name].path, files[name].content);
    const uri = monaco.Uri.file(files[name].path);
    const ok = await waitFor(() => monaco.editor.getModelMarkers({ resource: uri }).length > 0, 10000);
    const n = monaco.editor.getModelMarkers({ resource: uri }).length;
    report(`${label} worker diagnostics`, ok, `${n} marker(s), worker=${workers[label]}`);
  }

  open(files.css.path, files.css.content);
  await waitFor(() => workers.css === 'running', 5000);
  report('css worker', workers.css === 'running', `worker=${workers.css}`);

  // Edit -> dirty -> save via Rust -> clean.
  const target = files.save.path;
  open(target, files.save.content);
  editor.executeEdits('selftest', [
    { range: new monaco.Range(1, 1, 1, 1), text: 'edited by selftest\n' },
  ]);
  report('dirty after edit', models.get(target).dirty === true);
  save();
  const clean = await waitFor(() => models.get(target).dirty === false, 3000);
  report('clean after Rust save', clean);

  await waitFor(() => workers.editorWorkerService === 'running', 3000);
  report('editor worker', true, JSON.stringify(workers));

  let clip = 'n/a';
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.readText();
      clip = 'readText allowed';
    } catch (e) {
      clip = `readText rejected without a user gesture: ${e.name}`;
    }
  }
  report('clipboard (informational)', true, `${JSON.stringify(diagnostics())} ${clip}`);
  send({ type: 'selftest_done' });
}
