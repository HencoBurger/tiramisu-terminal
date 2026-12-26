import { defineConfig } from 'vite';

// Builds Monaco into dist/, which the Rust binary embeds (include_dir!) and
// serves from memory under /editor/. Entry and CSS get fixed names so the
// bootstrap in src/bridge.js can load them; chunks and workers keep hashes.
export default defineConfig({
  base: '/editor/',
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    cssCodeSplit: false,
    rollupOptions: {
      input: 'src/main.js',
      preserveEntrySignatures: 'exports-only',
      output: {
        entryFileNames: 'editor.js',
        chunkFileNames: 'chunks/[name]-[hash].js',
        assetFileNames: (info) =>
          info.names?.some((n) => n.endsWith('.css'))
            ? 'editor.css'
            : 'assets/[name]-[hash][extname]',
      },
    },
  },
});
