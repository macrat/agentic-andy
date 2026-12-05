import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  // エディター(Monaco)は窓に同梱するので、大きくても分けない
  build: { chunkSizeWarningLimit: 6000 },
});
