//! Embedded nvim: `nvim --embed` attached as an external UI (ext_linegrid).
//! Redraw events are applied to a pending grid and published to the UI on each
//! `flush`, so the UI never paints a half-applied batch. The UI sends input
//! back through a [`Cmd`] channel; one tokio task owns the RPC connection.

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use eframe::egui::{self, Color32};
use nvim_rs::compat::tokio::Compat;
use nvim_rs::{Handler, Neovim, UiAttachOptions, Value, create::tokio as create};
use tokio::process::{ChildStdin, Command};
use tokio::sync::mpsc;

/// The same theme the Go app bundles.
const THEME_VIM: &str = include_str!("../../internal/app/nvimtheme/codedark.vim");

/// IDE defaults + VS Code-style keys (a subset of the Go app's editorSetupLua),
/// and buffer-state notifications for the status bar.
const SETUP_LUA: &str = r#"
local chan = ...
vim.o.termguicolors = true
vim.o.number = true
vim.o.cursorline = true
vim.o.mouse = 'a'
vim.o.mousescroll = 'ver:1,hor:2'
vim.o.scrolloff = 3
vim.o.swapfile = false
vim.opt.shortmess:append('A')
local map = vim.keymap.set
map({'n','i','v'}, '<C-s>', '<cmd>write<cr>', {silent=true})
map({'n','i'}, '<C-z>', '<cmd>undo<cr>', {silent=true})
map({'n','i'}, '<C-y>', '<cmd>redo<cr>', {silent=true})
map('v', '<C-c>', '"+y', {silent=true})
map('v', '<C-x>', '"+d', {silent=true})
vim.api.nvim_create_autocmd({'BufEnter','BufModifiedSet','BufWritePost'}, {
  callback = function(ev)
    if vim.bo[ev.buf].buftype ~= '' then return end
    vim.rpcnotify(chan, 'tiramisu_buf', vim.api.nvim_buf_get_name(ev.buf), vim.bo[ev.buf].modified)
  end,
})
"#;

#[derive(Clone, Default)]
pub struct Cell {
    pub text: String,
    pub hl: u64,
}

#[derive(Clone, Copy, Default)]
pub struct Attr {
    pub fg: Option<Color32>,
    pub bg: Option<Color32>,
    pub sp: Option<Color32>,
    pub reverse: bool,
    pub underline: bool,
    pub undercurl: bool,
}

#[derive(Clone)]
pub struct Grid {
    pub width: usize,
    pub height: usize,
    pub cells: Vec<Cell>,
    pub cursor: (usize, usize),
    pub fg: Color32,
    pub bg: Color32,
    pub sp: Color32,
    pub attrs: HashMap<u64, Attr>,
    pub mode: String,
}

impl Default for Grid {
    fn default() -> Self {
        Grid {
            width: 0,
            height: 0,
            cells: Vec::new(),
            cursor: (0, 0),
            fg: Color32::from_rgb(0xd4, 0xd4, 0xd4),
            bg: Color32::from_rgb(0x1e, 0x1e, 0x1e),
            sp: Color32::RED,
            attrs: HashMap::new(),
            mode: "normal".into(),
        }
    }
}

fn int(v: &Value) -> i64 {
    v.as_i64().unwrap_or(0)
}

fn rgb(v: Option<&Value>) -> Option<Color32> {
    let n = v?.as_i64()?;
    (n >= 0).then(|| Color32::from_rgb((n >> 16) as u8, (n >> 8) as u8, n as u8))
}

impl Grid {
    pub fn row_text(&self, row: usize) -> String {
        self.cells[row * self.width..(row + 1) * self.width].iter().map(|c| c.text.as_str()).collect()
    }

    fn blank(&mut self) {
        self.cells = vec![Cell { text: " ".into(), hl: 0 }; self.width * self.height];
    }

    fn apply(&mut self, event: &str, a: &[Value]) {
        match event {
            "grid_resize" => {
                self.width = int(&a[1]).max(0) as usize;
                self.height = int(&a[2]).max(0) as usize;
                self.blank();
            }
            "grid_clear" => self.blank(),
            "default_colors_set" => {
                self.fg = rgb(a.first()).unwrap_or(self.fg);
                self.bg = rgb(a.get(1)).unwrap_or(self.bg);
                self.sp = rgb(a.get(2)).unwrap_or(self.sp);
            }
            "hl_attr_define" => {
                let mut attr = Attr::default();
                if let Some(map) = a[1].as_map() {
                    for (k, v) in map {
                        match k.as_str().unwrap_or_default() {
                            "foreground" => attr.fg = rgb(Some(v)),
                            "background" => attr.bg = rgb(Some(v)),
                            "special" => attr.sp = rgb(Some(v)),
                            "reverse" => attr.reverse = v.as_bool().unwrap_or(false),
                            "underline" => attr.underline = v.as_bool().unwrap_or(false),
                            "undercurl" => attr.undercurl = v.as_bool().unwrap_or(false),
                            _ => {}
                        }
                    }
                }
                self.attrs.insert(int(&a[0]) as u64, attr);
            }
            "grid_line" => {
                let row = int(&a[1]) as usize;
                let mut col = int(&a[2]) as usize;
                let mut hl = 0;
                for cell in a[3].as_array().map(Vec::as_slice).unwrap_or_default() {
                    let Some(cell) = cell.as_array() else { continue };
                    let text = cell[0].as_str().unwrap_or_default();
                    if let Some(id) = cell.get(1) {
                        hl = int(id) as u64;
                    }
                    let repeat = cell.get(2).map(int).unwrap_or(1).max(1) as usize;
                    for _ in 0..repeat {
                        if row < self.height && col < self.width {
                            self.cells[row * self.width + col] = Cell { text: text.to_string(), hl };
                        }
                        col += 1;
                    }
                }
            }
            "grid_cursor_goto" => self.cursor = (int(&a[1]) as usize, int(&a[2]) as usize),
            "grid_scroll" => {
                let (top, bot) = (int(&a[1]) as usize, int(&a[2]) as usize);
                let (left, right) = (int(&a[3]) as usize, int(&a[4]) as usize);
                let rows = int(&a[5]);
                let copy_row = |g: &mut Grid, dst: usize, src: usize| {
                    for c in left..right.min(g.width) {
                        g.cells[dst * g.width + c] = g.cells[src * g.width + c].clone();
                    }
                };
                if rows > 0 {
                    for r in top..bot.saturating_sub(rows as usize) {
                        copy_row(self, r, r + rows as usize);
                    }
                } else {
                    let up = (-rows) as usize;
                    for r in (top + up..bot).rev() {
                        copy_row(self, r, r - up);
                    }
                }
            }
            "mode_change" => self.mode = a[0].as_str().unwrap_or("normal").to_string(),
            _ => {}
        }
    }
}

/// What the status bar shows about the editor.
#[derive(Clone, Default)]
pub struct BufState {
    pub file: Option<PathBuf>,
    pub modified: bool,
    pub exited: bool,
    pub error: Option<String>,
}

/// State shared between the nvim task and the UI thread.
#[derive(Default)]
pub struct Shared {
    pub grid: Mutex<Grid>,
    pub buf: Mutex<BufState>,
    /// UI-side frame CPU time, written by the UI, read by the self-test.
    pub frames: AtomicU64,
    pub frame_us_total: AtomicU64,
    pub frame_us_max: AtomicU64,
    /// Set by the self-test; main() exits with it once the window has closed.
    /// (process::exit from this thread would tear down Vulkan under the renderer.)
    pub exit_code: Mutex<Option<i32>>,
}

impl Shared {
    pub fn record_frame(&self, secs: f32) {
        let us = (secs * 1e6) as u64;
        self.frames.fetch_add(1, Ordering::Relaxed);
        self.frame_us_total.fetch_add(us, Ordering::Relaxed);
        self.frame_us_max.fetch_max(us, Ordering::Relaxed);
    }

    fn finish(&self, ctx: &egui::Context, code: i32) {
        *self.exit_code.lock().unwrap() = Some(code);
        ctx.send_viewport_cmd(egui::ViewportCommand::Close);
        ctx.request_repaint();
    }

    fn reset_frames(&self) {
        self.frames.store(0, Ordering::Relaxed);
        self.frame_us_total.store(0, Ordering::Relaxed);
        self.frame_us_max.store(0, Ordering::Relaxed);
    }
}

pub enum Cmd {
    Input(String),
    Mouse { button: &'static str, action: &'static str, modifier: String, row: usize, col: usize },
    Resize(usize, usize),
    Open(PathBuf),
    Paste(String),
}

#[derive(Clone)]
struct RedrawHandler {
    pending: Arc<Mutex<Grid>>,
    shared: Arc<Shared>,
    ctx: egui::Context,
}

#[async_trait]
impl Handler for RedrawHandler {
    type Writer = Compat<ChildStdin>;

    async fn handle_notify(&self, name: String, args: Vec<Value>, _nvim: Neovim<Self::Writer>) {
        match name.as_str() {
            "redraw" => {
                let mut pending = self.pending.lock().unwrap();
                for batch in &args {
                    let Some(batch) = batch.as_array() else { continue };
                    let event = batch[0].as_str().unwrap_or_default();
                    if event == "flush" {
                        *self.shared.grid.lock().unwrap() = pending.clone();
                        self.ctx.request_repaint();
                        continue;
                    }
                    for call in &batch[1..] {
                        if let Some(call) = call.as_array() {
                            pending.apply(event, call);
                        }
                    }
                }
            }
            "tiramisu_buf" => {
                let mut buf = self.shared.buf.lock().unwrap();
                let file = args.first().and_then(Value::as_str).unwrap_or_default();
                buf.file = (!file.is_empty()).then(|| PathBuf::from(file));
                buf.modified = args.get(1).and_then(Value::as_bool).unwrap_or(false);
                self.ctx.request_repaint();
            }
            _ => {}
        }
    }
}

/// Starts nvim on a background tokio runtime and returns the command channel.
pub fn spawn(
    ctx: egui::Context,
    shared: Arc<Shared>,
    root: PathBuf,
    initial: Option<PathBuf>,
    selftest: bool,
) -> mpsc::UnboundedSender<Cmd> {
    let (tx, rx) = mpsc::unbounded_channel();
    std::thread::spawn(move || {
        let rt = tokio::runtime::Runtime::new().expect("tokio runtime");
        rt.block_on(async move {
            if let Err(e) = run(ctx.clone(), shared.clone(), rx, root, initial, selftest).await {
                eprintln!("nvim: {e}");
                if selftest {
                    shared.finish(&ctx, 1);
                }
                shared.buf.lock().unwrap().error = Some(e);
                ctx.request_repaint();
            }
        });
    });
    tx
}

async fn run(
    ctx: egui::Context,
    shared: Arc<Shared>,
    mut rx: mpsc::UnboundedReceiver<Cmd>,
    root: PathBuf,
    initial: Option<PathBuf>,
    selftest: bool,
) -> Result<(), String> {
    let handler = RedrawHandler { pending: Default::default(), shared: shared.clone(), ctx: ctx.clone() };
    let mut cmd = Command::new("nvim");
    cmd.arg("--embed").current_dir(&root);
    let (nvim, io, _child) = create::new_child_cmd(&mut cmd, handler)
        .await
        .map_err(|e| format!("can't start nvim: {e}"))?;

    // The io loop ends when nvim exits (crash or :q).
    {
        let (shared, ctx) = (shared.clone(), ctx.clone());
        tokio::spawn(async move {
            let _ = io.await;
            shared.buf.lock().unwrap().exited = true;
            ctx.request_repaint();
        });
    }

    let err = |e: Box<nvim_rs::error::CallError>| e.to_string();
    let info = nvim.get_api_info().await.map_err(err)?;
    let chan = info.first().cloned().unwrap_or(Value::from(0));
    nvim.exec_lua(SETUP_LUA, vec![chan]).await.map_err(err)?;
    // The theme needs a real script context (scriptencoding, <SID> functions),
    // so source it from a file like the Go app does.
    let theme = std::env::temp_dir().join("tiramisu-egui-codedark.vim");
    std::fs::write(&theme, THEME_VIM).map_err(|e| format!("write theme: {e}"))?;
    let theme = Value::from(theme.to_string_lossy().as_ref());
    nvim.exec_lua("vim.cmd.source(vim.fn.fnameescape(...))", vec![theme]).await.map_err(err)?;

    let mut opts = UiAttachOptions::new();
    opts.set_rgb(true).set_linegrid_external(true);
    nvim.ui_attach(120, 40, &opts).await.map_err(err)?;

    if let Some(path) = &initial {
        open(&nvim, path).await;
    }
    if selftest {
        let (nvim, shared, root, ctx) = (nvim.clone(), shared.clone(), root.clone(), ctx.clone());
        tokio::spawn(async move { run_selftest(nvim, shared, root, ctx).await });
    }

    while let Some(cmd) = rx.recv().await {
        let result = match cmd {
            Cmd::Input(keys) => nvim.input(&keys).await.map(|_| ()),
            Cmd::Mouse { button, action, modifier, row, col } => {
                nvim.input_mouse(button, action, &modifier, 0, row as i64, col as i64).await
            }
            Cmd::Resize(cols, rows) => nvim.ui_try_resize(cols as i64, rows as i64).await,
            Cmd::Open(path) => {
                open(&nvim, &path).await;
                Ok(())
            }
            Cmd::Paste(text) => nvim.paste(&text, true, -1).await.map(|_| ()),
        };
        if let Err(e) = result {
            eprintln!("nvim: {e}");
        }
    }
    Ok(())
}

async fn open(nvim: &Neovim<Compat<ChildStdin>>, path: &Path) {
    let path = Value::from(path.to_string_lossy().as_ref());
    if let Err(e) = nvim.exec_lua("vim.cmd.edit(vim.fn.fnameescape(...))", vec![path]).await {
        eprintln!("nvim open: {e}");
    }
}

// --- self-test (TIRAMISU_SELFTEST=1): exercises the plumbing without a human.

pub const SELFTEST_FILES: &[(&str, &str)] = &[("selftest.txt", "original\n")];

async fn wait_for(mut pred: impl FnMut() -> bool, ms: u64) -> bool {
    for _ in 0..ms / 50 {
        if pred() {
            return true;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    pred()
}

async fn run_selftest(nvim: Neovim<Compat<ChildStdin>>, shared: Arc<Shared>, root: PathBuf, ctx: egui::Context) {
    let mut failures = 0;
    let mut report = |name: &str, ok: bool, detail: String| {
        failures += usize::from(!ok);
        println!("[{}] {name}  {detail}", if ok { "PASS" } else { "FAIL" });
    };
    let target = root.join("selftest.txt");
    let grid_has = |needle: &str| {
        let g = shared.grid.lock().unwrap();
        (0..g.height).any(|r| g.row_text(r).contains(needle))
    };

    open(&nvim, &target).await;
    let ok = wait_for(|| shared.buf.lock().unwrap().file.as_deref() == Some(target.as_path()), 5000).await;
    report("file opened", ok, format!("{}", target.display()));
    let ok = wait_for(|| grid_has("original"), 3000).await;
    report("grid shows file content", ok, String::new());

    let _ = nvim.input("ggIedited by selftest<CR><Esc>").await;
    let ok = wait_for(|| shared.buf.lock().unwrap().modified, 3000).await;
    report("dirty after edit", ok, String::new());
    let ok = wait_for(|| grid_has("edited by selftest"), 3000).await;
    report("grid shows edit", ok, String::new());

    let _ = nvim.input("<C-s>").await;
    let ok = wait_for(|| !shared.buf.lock().unwrap().modified, 3000).await;
    report("clean after Ctrl+S", ok, String::new());
    let saved = std::fs::read_to_string(&target).unwrap_or_default();
    report("edit reached disk", saved == "edited by selftest\noriginal\n", format!("{saved:?}"));

    // Scroll bench: a long file, 300 one-line scrolls, UI frame CPU time.
    let bench = root.join("bench.rs");
    let line = "    let value = compute(alpha, beta, gamma); // some code-shaped filler text\n";
    let _ = std::fs::write(&bench, line.repeat(5000));
    open(&nvim, &bench).await;
    wait_for(|| shared.buf.lock().unwrap().file.as_deref() == Some(bench.as_path()), 5000).await;
    tokio::time::sleep(Duration::from_millis(300)).await;
    shared.reset_frames();
    let start = std::time::Instant::now();
    for _ in 0..300 {
        let _ = nvim.input("<C-e>").await;
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    tokio::time::sleep(Duration::from_millis(300)).await;
    let frames = shared.frames.load(Ordering::Relaxed).max(1);
    let avg = shared.frame_us_total.load(Ordering::Relaxed) as f64 / frames as f64 / 1000.0;
    let max = shared.frame_us_max.load(Ordering::Relaxed) as f64 / 1000.0;
    report(
        "scroll bench (informational)",
        true,
        format!("{frames} frames in {:.2}s, UI CPU per frame avg {avg:.2} ms, max {max:.2} ms", start.elapsed().as_secs_f64()),
    );

    println!("selftest: {failures} failure(s)");
    let _ = nvim.command("qa!").await;
    shared.finish(&ctx, i32::from(failures > 0));
}
