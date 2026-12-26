use std::borrow::Cow;
use std::collections::{BTreeMap, HashSet};
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::rc::Rc;

use dioxus::desktop::wry::http::Response;
use dioxus::desktop::{Config, LogicalSize, WindowBuilder, use_asset_handler};
use dioxus::document::Eval;
use dioxus::prelude::*;
use include_dir::{Dir, include_dir};
use serde_json::{Value, json};

// Compiled into the binary: the webview loads everything from memory, no server.
const CSS: &str = include_str!("../assets/main.css");
const BRIDGE_JS: &str = include_str!("bridge.js");
// Monaco, bundled by Vite (editor/) and served under /editor/.
static EDITOR_DIST: Dir = include_dir!("$CARGO_MANIFEST_DIR/editor/dist");

// Directories left out of the sidebar listing.
const SKIP_DIRS: &[&str] = &["target", "node_modules", "dist", "build"];
const MAX_FILES: usize = 2000;

fn main() {
    let window = WindowBuilder::new()
        .with_title("Tiramisu")
        .with_inner_size(LogicalSize::new(1200.0, 800.0));

    dioxus::LaunchBuilder::desktop()
        .with_cfg(Config::new().with_window(window).with_menu(None))
        .launch(App);
}

/// What to show: `tiramisu [dir|file]`, defaulting to the current directory.
/// TIRAMISU_SELFTEST=1 writes fixture files into the root, drives the editor
/// through them and exits non-zero on any failure.
struct Workspace {
    root: PathBuf,
    initial: Option<PathBuf>,
    selftest: bool,
}

impl Workspace {
    fn from_env() -> Self {
        let selftest = std::env::var_os("TIRAMISU_SELFTEST").is_some();
        let arg = std::env::args_os().nth(1).map(PathBuf::from).unwrap_or_else(|| ".".into());
        let arg = arg.canonicalize().unwrap_or(arg);
        let (root, initial) = if arg.is_file() {
            (arg.parent().unwrap_or(Path::new("/")).to_path_buf(), Some(arg))
        } else {
            let main_rs = arg.join("src/main.rs");
            (arg, main_rs.is_file().then_some(main_rs))
        };
        if selftest {
            for (name, content) in SELFTEST_FILES {
                std::fs::write(root.join(name), content).expect("write selftest fixture");
            }
        }
        Workspace { root, initial, selftest }
    }

    fn rel<'a>(&self, path: &'a Path) -> Cow<'a, str> {
        path.strip_prefix(&self.root).unwrap_or(path).to_string_lossy()
    }
}

const SELFTEST_FILES: &[(&str, &str)] = &[
    ("selftest.json", "{ \"a\": 1, }\n"),
    ("selftest.ts", "const n: number = \"text\";\n"),
    ("selftest.css", "body { color: red; }\n"),
    ("selftest.txt", "original\n"),
];

fn list_files(root: &Path) -> Vec<PathBuf> {
    fn walk(dir: &Path, depth: usize, out: &mut Vec<PathBuf>) {
        let Ok(entries) = std::fs::read_dir(dir) else { return };
        let mut entries: Vec<_> = entries.flatten().map(|e| e.path()).collect();
        entries.sort();
        for path in entries {
            if out.len() >= MAX_FILES {
                return;
            }
            let name = path.file_name().unwrap_or_default().to_string_lossy();
            if name.starts_with('.') {
                continue;
            }
            if path.is_dir() {
                if depth < 4 && !SKIP_DIRS.contains(&name.as_ref()) {
                    walk(&path, depth + 1, out);
                }
            } else {
                out.push(path);
            }
        }
    }
    let mut out = Vec::new();
    walk(root, 0, &mut out);
    out
}

fn serve_editor(path: &str) -> Response<Cow<'static, [u8]>> {
    let rel = path.trim_start_matches('/').strip_prefix("editor/").unwrap_or("");
    match EDITOR_DIST.get_file(rel) {
        Some(file) => Response::builder()
            .header("Content-Type", mime_type(rel))
            .body(Cow::Borrowed(file.contents()))
            .unwrap(),
        None => Response::builder().status(404).body(Cow::Borrowed(&b"not found"[..])).unwrap(),
    }
}

fn mime_type(path: &str) -> &'static str {
    match path.rsplit('.').next() {
        Some("js") => "text/javascript",
        Some("css") => "text/css",
        Some("ttf") => "font/ttf",
        Some("json") => "application/json",
        Some("svg") => "image/svg+xml",
        Some("wasm") => "application/wasm",
        _ => "application/octet-stream",
    }
}

fn open_file(eval: &Eval, path: &Path) -> Result<(), String> {
    let content = std::fs::read_to_string(path).map_err(|e| format!("Can't open {}: {e}", path.display()))?;
    eval.send(json!({ "cmd": "open", "path": path, "content": content }))
        .map_err(|e| format!("Editor not reachable: {e:?}"))
}

fn start_selftest(eval: &Eval, root: &Path) {
    let file = |name: &str| {
        let path = root.join(name);
        let content = std::fs::read_to_string(&path).unwrap_or_default();
        json!({ "path": path, "content": content })
    };
    let files = json!({
        "json": file("selftest.json"),
        "ts": file("selftest.ts"),
        "css": file("selftest.css"),
        "save": file("selftest.txt"),
    });
    let _ = eval.send(json!({ "cmd": "selftest", "files": files }));
}

#[component]
fn App() -> Element {
    let ws = use_hook(|| Rc::new(Workspace::from_env()));
    let files = use_hook(|| list_files(&ws.root));
    use_asset_handler("editor", |request, responder| {
        responder.respond(serve_editor(request.uri().path()))
    });

    let mut bridge = use_signal(|| None::<Eval>);
    let mut active = use_signal(|| None::<PathBuf>);
    let mut dirty = use_signal(HashSet::<PathBuf>::new);
    let mut language = use_signal(String::new);
    let mut cursor = use_signal(|| (1u64, 1u64));
    let mut workers = use_signal(BTreeMap::<String, String>::new);
    let mut webview = use_signal(String::new);
    let mut status = use_signal(|| "Loading editor…".to_string());

    let ws_bridge = ws.clone();
    use_future(move || {
        let ws = ws_bridge.clone();
        async move {
            let mut eval = document::eval(BRIDGE_JS);
            bridge.set(Some(eval.clone()));
            let mut failures = 0;
            while let Ok(msg) = eval.recv::<Value>().await {
                let path = msg["path"].as_str().map(PathBuf::from);
                match msg["type"].as_str().unwrap_or_default() {
                    "ready" => {
                        let yes_no = |key: &str| if msg[key] == true { "yes" } else { "no" };
                        webview.set(format!(
                            "{} · secure context: {} · clipboard API: {}",
                            msg["origin"].as_str().unwrap_or("?"),
                            yes_no("secureContext"),
                            yes_no("clipboardApi"),
                        ));
                        status.set("Ready".into());
                        if ws.selftest {
                            start_selftest(&eval, &ws.root);
                        } else if let Some(initial) = &ws.initial {
                            if let Err(e) = open_file(&eval, initial) {
                                status.set(e);
                            }
                        }
                    }
                    "opened" => {
                        active.set(path);
                        language.set(msg["language"].as_str().unwrap_or_default().to_string());
                    }
                    "dirty" => {
                        if let Some(path) = path {
                            if msg["dirty"] == true {
                                dirty.write().insert(path);
                            } else {
                                dirty.write().remove(&path);
                            }
                        }
                    }
                    "cursor" => {
                        cursor.set((msg["line"].as_u64().unwrap_or(1), msg["col"].as_u64().unwrap_or(1)));
                    }
                    "save" => {
                        let Some(path) = path else { continue };
                        let content = msg["content"].as_str().unwrap_or_default();
                        match std::fs::write(&path, content) {
                            Ok(()) => {
                                let _ = eval.send(json!({ "cmd": "saved", "path": path, "version": msg["version"] }));
                                status.set(format!("Saved {}", ws.rel(&path)));
                            }
                            Err(e) => status.set(format!("Save failed: {e}")),
                        }
                    }
                    "worker" => {
                        let label = msg["label"].as_str().unwrap_or("?").replace("editorWorkerService", "editor");
                        let state = msg["state"].as_str().unwrap_or("?").to_string();
                        if ws.selftest {
                            println!("[worker] {label}: {state}");
                        }
                        workers.write().insert(label, state);
                    }
                    "selftest" => {
                        let ok = msg["ok"] == true;
                        failures += usize::from(!ok);
                        let verdict = if ok { "PASS" } else { "FAIL" };
                        println!("[{verdict}] {}  {}", msg["name"].as_str().unwrap_or("?"), msg["detail"].as_str().unwrap_or(""));
                    }
                    "selftest_done" => {
                        let saved = std::fs::read_to_string(ws.root.join("selftest.txt")).unwrap_or_default();
                        let on_disk = saved == "edited by selftest\noriginal\n";
                        failures += usize::from(!on_disk);
                        println!("[{}] edit reached disk  {saved:?}", if on_disk { "PASS" } else { "FAIL" });
                        println!("selftest: {failures} failure(s)");
                        let _ = std::io::stdout().flush();
                        std::process::exit(i32::from(failures > 0));
                    }
                    "error" => {
                        let message = msg["message"].as_str().unwrap_or("unknown error").to_string();
                        eprintln!("editor error: {message}");
                        status.set(format!("Editor error: {message}"));
                        if ws.selftest {
                            std::process::exit(1);
                        }
                    }
                    _ => {}
                }
            }
        }
    });

    let active_path = active();
    let worker_summary = workers
        .read()
        .iter()
        .map(|(label, state)| format!("{label}: {state}"))
        .collect::<Vec<_>>()
        .join(", ");

    rsx! {
        style { {CSS} }
        div { class: "app",
            nav { class: "sidebar",
                for path in files.iter().cloned() {
                    div {
                        key: "{path.display()}",
                        class: if active_path.as_ref() == Some(&path) { "file active" } else { "file" },
                        title: "{path.display()}",
                        onclick: {
                            let path = path.clone();
                            move |_| {
                                if let Some(eval) = bridge.read().as_ref() {
                                    if let Err(e) = open_file(eval, &path) {
                                        status.set(e);
                                    }
                                }
                            }
                        },
                        if dirty.read().contains(&path) {
                            span { class: "dot", "● " }
                        }
                        "{ws.rel(&path)}"
                    }
                }
            }
            div { id: "monaco" }
            footer { class: "statusbar",
                span {
                    if let Some(path) = &active_path {
                        "{ws.rel(path)}"
                        if dirty.read().contains(path) { " ●" }
                    }
                }
                span { "{language}" }
                span { "Ln {cursor().0}, Col {cursor().1}" }
                span { class: "spacer" }
                span { title: "{webview}", "workers: {worker_summary}" }
                span { "{status}" }
            }
        }
    }
}
