//! egui spike: the same layout as the Dioxus/Monaco spike (file list, editor,
//! status bar), but fully native: no webview, no port. The editor is
//! `nvim --embed` whose screen grid is painted by egui on the GPU (wgpu).

mod nvim;

use std::path::{Path, PathBuf};
use std::sync::Arc;

use eframe::egui::{
    self, Align2, Color32, CornerRadius, EventFilter, FontId, Key, Modifiers, PointerButton, Pos2, Rect, Sense,
    Stroke, Vec2, pos2, vec2,
};
use tokio::sync::mpsc::UnboundedSender;

use nvim::{Cmd, Shared};

// Directories left out of the sidebar listing.
const SKIP_DIRS: &[&str] = &["target", "node_modules", "dist", "build"];
const MAX_FILES: usize = 2000;
const FONT_SIZE: f32 = 14.0;

fn main() -> eframe::Result {
    let options = eframe::NativeOptions {
        viewport: egui::ViewportBuilder::default()
            .with_title("Tiramisu (egui)")
            .with_inner_size([1200.0, 800.0]),
        renderer: eframe::Renderer::Wgpu,
        ..Default::default()
    };
    let shared = Arc::new(Shared::default());
    let app_shared = shared.clone();
    eframe::run_native("tiramisu-egui", options, Box::new(|cc| Ok(Box::new(App::new(cc, app_shared)))))?;
    if let Some(code) = *shared.exit_code.lock().unwrap() {
        std::process::exit(code);
    }
    Ok(())
}

/// What to show: `tiramisu-egui [dir|file]`, defaulting to the current
/// directory. TIRAMISU_SELFTEST=1 writes a fixture into the root, drives
/// nvim through an edit/save round trip plus a scroll bench, and exits.
struct App {
    root: PathBuf,
    files: Vec<PathBuf>,
    shared: Arc<Shared>,
    tx: UnboundedSender<Cmd>,
    sent_size: (usize, usize),
    scroll_acc: f32,
    last_cell: Option<(usize, usize)>,
}

impl App {
    fn new(cc: &eframe::CreationContext<'_>, shared: Arc<Shared>) -> Self {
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
            for (name, content) in nvim::SELFTEST_FILES {
                std::fs::write(root.join(name), content).expect("write selftest fixture");
            }
        }
        let tx = nvim::spawn(cc.egui_ctx.clone(), shared.clone(), root.clone(), initial, selftest);
        App {
            files: list_files(&root),
            root,
            shared,
            tx,
            sent_size: (0, 0),
            scroll_acc: 0.0,
            last_cell: None,
        }
    }

    fn rel<'a>(&self, path: &'a Path) -> std::borrow::Cow<'a, str> {
        path.strip_prefix(&self.root).unwrap_or(path).to_string_lossy()
    }

    fn send(&self, cmd: Cmd) {
        let _ = self.tx.send(cmd);
    }

    fn sidebar(&mut self, ui: &mut egui::Ui, active: Option<&Path>) {
        egui::ScrollArea::vertical().auto_shrink(false).show(ui, |ui| {
            for path in &self.files {
                let is_active = active == Some(path.as_path());
                if ui.selectable_label(is_active, self.rel(path)).clicked() {
                    let _ = self.tx.send(Cmd::Open(path.clone()));
                }
            }
        });
    }

    fn editor(&mut self, ui: &mut egui::Ui) {
        let font = FontId::monospace(FONT_SIZE);
        let (cw, ch) = ui.ctx().fonts_mut(|f| (f.glyph_width(&font, 'M'), f.row_height(&font)));
        let rect = ui.available_rect_before_wrap();
        let response = ui.allocate_rect(rect, Sense::click_and_drag());

        // Keep keyboard focus on the editor (the only text target) and stop
        // egui using Tab/arrows/Esc for its own focus navigation.
        if ui.memory(|m| m.focused().is_none()) || response.clicked() {
            response.request_focus();
        }
        let filter = EventFilter { tab: true, horizontal_arrows: true, vertical_arrows: true, escape: true };
        ui.memory_mut(|m| m.set_focus_lock_filter(response.id, filter));

        let size = (((rect.width() / cw).floor() as usize).max(1), ((rect.height() / ch).floor() as usize).max(1));
        if size != self.sent_size {
            self.sent_size = size;
            self.send(Cmd::Resize(size.0, size.1));
        }

        let cell_at = |p: Pos2| {
            let v = p - rect.min;
            (((v.y / ch).max(0.0) as usize).min(size.1 - 1), ((v.x / cw).max(0.0) as usize).min(size.0 - 1))
        };
        if response.has_focus() {
            self.keyboard(ui);
        }
        self.mouse(ui, &response, cell_at, ch);

        paint_grid(ui.painter_at(rect), rect, &self.shared.grid.lock().unwrap(), &font, cw, ch);
    }

    fn keyboard(&self, ui: &egui::Ui) {
        let mut keys = String::new();
        for event in ui.input(|i| i.events.clone()) {
            match event {
                egui::Event::Text(text) => {
                    for c in text.chars() {
                        if c == '<' { keys.push_str("<lt>") } else { keys.push(c) }
                    }
                }
                egui::Event::Key { key, pressed: true, modifiers, .. } => {
                    if let Some(k) = nvim_key(key, modifiers) {
                        keys.push_str(&k);
                    }
                }
                egui::Event::Copy => keys.push_str("<C-c>"),
                egui::Event::Cut => keys.push_str("<C-x>"),
                egui::Event::Paste(text) => {
                    if !keys.is_empty() {
                        self.send(Cmd::Input(std::mem::take(&mut keys)));
                    }
                    self.send(Cmd::Paste(text));
                }
                _ => {}
            }
        }
        if !keys.is_empty() {
            self.send(Cmd::Input(keys));
        }
    }

    fn mouse(&mut self, ui: &egui::Ui, response: &egui::Response, cell_at: impl Fn(Pos2) -> (usize, usize), ch: f32) {
        let (pos, pressed, released, down, mods, scroll) = ui.input(|i| {
            (
                i.pointer.interact_pos(),
                i.pointer.button_pressed(PointerButton::Primary),
                i.pointer.button_released(PointerButton::Primary),
                i.pointer.primary_down(),
                i.modifiers,
                i.events.iter().fold(0.0, |acc, e| match e {
                    // Wheel notches arrive in lines, touchpads in points.
                    egui::Event::MouseWheel { unit, delta, .. } => {
                        acc + match unit {
                            egui::MouseWheelUnit::Point => delta.y,
                            egui::MouseWheelUnit::Line => delta.y * ch,
                            egui::MouseWheelUnit::Page => delta.y * response.rect.height(),
                        }
                    }
                    _ => acc,
                }),
            )
        });
        let modifier = mouse_mods(mods);
        if response.hovered() && scroll != 0.0 {
            // mousescroll=ver:1, so one wheel event per text row scrolled.
            self.scroll_acc += scroll;
            let (row, col) = pos.map(&cell_at).unwrap_or((0, 0));
            while self.scroll_acc.abs() >= ch {
                let action = if self.scroll_acc > 0.0 { "up" } else { "down" };
                self.scroll_acc -= ch * self.scroll_acc.signum();
                self.send(Cmd::Mouse { button: "wheel", action, modifier: modifier.clone(), row, col });
            }
        }
        let Some(pos) = pos else { return };
        let cell = cell_at(pos);
        if pressed && response.hovered() {
            self.last_cell = Some(cell);
            self.send(Cmd::Mouse { button: "left", action: "press", modifier, row: cell.0, col: cell.1 });
        } else if down && self.last_cell.is_some() && self.last_cell != Some(cell) {
            self.last_cell = Some(cell);
            self.send(Cmd::Mouse { button: "left", action: "drag", modifier, row: cell.0, col: cell.1 });
        } else if released && self.last_cell.take().is_some() {
            self.send(Cmd::Mouse { button: "left", action: "release", modifier, row: cell.0, col: cell.1 });
        }
    }
}

impl eframe::App for App {
    fn ui(&mut self, ui: &mut egui::Ui, frame: &mut eframe::Frame) {
        if let Some(secs) = frame.info().cpu_usage {
            self.shared.record_frame(secs);
        }
        let buf = self.shared.buf.lock().unwrap().clone();
        let mode = self.shared.grid.lock().unwrap().mode.clone();

        egui::Panel::bottom("status")
            .exact_size(24.0)
            .frame(egui::Frame::new().fill(Color32::from_rgb(0x00, 0x7a, 0xcc)).inner_margin(egui::Margin::symmetric(10, 0)))
            .show(ui, |ui| {
                ui.horizontal_centered(|ui| {
                    ui.visuals_mut().override_text_color = Some(Color32::WHITE);
                    if let Some(file) = &buf.file {
                        let dot = if buf.modified { " ●" } else { "" };
                        ui.label(format!("{}{dot}", self.rel(file)));
                    }
                    ui.label(&mode);
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if let Some(err) = &buf.error {
                            ui.label(format!("nvim error: {err}"));
                        } else if buf.exited {
                            ui.label("nvim exited");
                        } else {
                            ui.label("Ready");
                        }
                        if let Some(secs) = frame.info().cpu_usage {
                            ui.label(format!("frame CPU {:.2} ms", secs * 1000.0));
                        }
                    });
                });
            });
        egui::Panel::left("files")
            .default_size(240.0)
            .resizable(true)
            .show(ui, |ui| self.sidebar(ui, buf.file.as_deref()));
        egui::CentralPanel::no_frame().show(ui, |ui| self.editor(ui));
    }
}

fn paint_grid(painter: egui::Painter, rect: Rect, g: &nvim::Grid, font: &FontId, cw: f32, ch: f32) {
    painter.rect_filled(rect, CornerRadius::ZERO, g.bg);
    let colors = |hl: u64| {
        let a = g.attrs.get(&hl).copied().unwrap_or_default();
        let (fg, bg) = (a.fg.unwrap_or(g.fg), a.bg.unwrap_or(g.bg));
        let (fg, bg) = if a.reverse { (bg, fg) } else { (fg, bg) };
        (fg, bg, a)
    };
    for row in 0..g.height {
        let y = rect.top() + row as f32 * ch;
        let cells = &g.cells[row * g.width..(row + 1) * g.width];
        let mut col = 0;
        // One run per stretch of cells with the same highlight.
        while col < cells.len() {
            let hl = cells[col].hl;
            let end = col + cells[col..].iter().take_while(|c| c.hl == hl).count();
            let (fg, bg, attr) = colors(hl);
            let x = rect.left() + col as f32 * cw;
            let run = Rect::from_min_size(pos2(x, y), vec2((end - col) as f32 * cw, ch));
            if bg != g.bg {
                painter.rect_filled(run, CornerRadius::ZERO, bg);
            }
            let text: String = cells[col..end].iter().map(|c| c.text.as_str()).collect();
            if !text.trim().is_empty() {
                if text.is_ascii() {
                    painter.text(pos2(x, y), Align2::LEFT_TOP, text, font.clone(), fg);
                } else {
                    // Wide/combining glyphs: place each cell on the grid.
                    for (i, c) in cells[col..end].iter().enumerate() {
                        if !c.text.is_empty() && c.text != " " {
                            painter.text(pos2(x + i as f32 * cw, y), Align2::LEFT_TOP, &c.text, font.clone(), fg);
                        }
                    }
                }
            }
            if attr.underline || attr.undercurl {
                let ly = y + ch - 1.0;
                painter.line_segment([pos2(run.left(), ly), pos2(run.right(), ly)], Stroke::new(1.0, attr.sp.unwrap_or(fg)));
            }
            col = end;
        }
    }

    let (row, col) = g.cursor;
    if row < g.height && col < g.width {
        let cell = &g.cells[row * g.width + col];
        let (fg, bg, _) = colors(cell.hl);
        let origin = rect.min + Vec2::new(col as f32 * cw, row as f32 * ch);
        if g.mode.starts_with("insert") || g.mode.starts_with("cmdline") {
            painter.rect_filled(Rect::from_min_size(origin, vec2(2.0, ch)), CornerRadius::ZERO, fg);
        } else if g.mode.starts_with("replace") {
            painter.rect_filled(Rect::from_min_size(origin + vec2(0.0, ch - 2.0), vec2(cw, 2.0)), CornerRadius::ZERO, fg);
        } else {
            painter.rect_filled(Rect::from_min_size(origin, vec2(cw, ch)), CornerRadius::ZERO, fg);
            painter.text(origin, Align2::LEFT_TOP, &cell.text, font.clone(), bg);
        }
    }
}

/// nvim key notation for keys that don't arrive as Text events: specials, and
/// anything with Ctrl/Alt held.
fn nvim_key(key: Key, m: Modifiers) -> Option<String> {
    let special = match key {
        Key::Enter => Some("CR"),
        Key::Escape => Some("Esc"),
        Key::Backspace => Some("BS"),
        Key::Tab => Some("Tab"),
        Key::Delete => Some("Del"),
        Key::Insert => Some("Insert"),
        Key::ArrowUp => Some("Up"),
        Key::ArrowDown => Some("Down"),
        Key::ArrowLeft => Some("Left"),
        Key::ArrowRight => Some("Right"),
        Key::Home => Some("Home"),
        Key::End => Some("End"),
        Key::PageUp => Some("PageUp"),
        Key::PageDown => Some("PageDown"),
        Key::F1 => Some("F1"),
        Key::F2 => Some("F2"),
        Key::F3 => Some("F3"),
        Key::F4 => Some("F4"),
        Key::F5 => Some("F5"),
        Key::F6 => Some("F6"),
        Key::F7 => Some("F7"),
        Key::F8 => Some("F8"),
        Key::F9 => Some("F9"),
        Key::F10 => Some("F10"),
        Key::F11 => Some("F11"),
        Key::F12 => Some("F12"),
        Key::Space if m.ctrl || m.alt => Some("Space"),
        _ => None,
    };
    let mut mods = String::new();
    if m.ctrl {
        mods.push_str("C-");
    }
    if m.alt {
        mods.push_str("A-");
    }
    if let Some(name) = special {
        if m.shift {
            mods.push_str("S-");
        }
        return Some(format!("<{mods}{name}>"));
    }
    if !(m.ctrl || m.alt) {
        return None; // plain characters come through Event::Text
    }
    let sym = key.symbol_or_name();
    let sym = if sym.len() == 1 { sym.to_lowercase() } else { return None };
    if m.shift {
        mods.push_str("S-");
    }
    Some(format!("<{mods}{sym}>"))
}

fn mouse_mods(m: Modifiers) -> String {
    let mut s = String::new();
    if m.ctrl {
        s.push('C');
    }
    if m.shift {
        s.push('S');
    }
    if m.alt {
        s.push('A');
    }
    s
}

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
