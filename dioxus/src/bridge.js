// Boots the embedded Monaco bundle and pumps messages both ways. Runs as a
// Dioxus eval: dioxus.send() arrives at Rust's Eval::recv(), and Rust's
// Eval::send() arrives at dioxus.recv(). Everything under /editor/ is served
// from the binary by the "editor" asset handler in main.rs.
try {
  const css = document.createElement('link');
  css.rel = 'stylesheet';
  css.href = '/editor/editor.css';
  document.head.appendChild(css);

  let el;
  while (!(el = document.getElementById('monaco'))) {
    await new Promise((r) => setTimeout(r, 16));
  }
  const editor = await import('/editor/editor.js');
  editor.connect((msg) => dioxus.send(msg));
  editor.mount(el);
  dioxus.send({ type: 'ready', ...editor.diagnostics() });
  while (true) {
    editor.handle(await dioxus.recv());
  }
} catch (e) {
  dioxus.send({ type: 'error', message: String((e && e.stack) || e) });
}
