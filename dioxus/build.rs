// The Monaco bundle is embedded with include_dir!, which doesn't tell cargo to
// rebuild when editor/dist changes, so watch it here, and fail early with a
// hint when it hasn't been built yet.
fn main() {
    println!("cargo:rerun-if-changed=editor/dist");
    if !std::path::Path::new("editor/dist/editor.js").exists() {
        panic!("editor/dist is missing: run `npm ci && npm run build` in dioxus/editor first");
    }
}
