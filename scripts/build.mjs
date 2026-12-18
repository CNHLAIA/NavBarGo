import { copyFile, mkdir } from "node:fs/promises";

const output = new URL("../dist/web/", import.meta.url);
await mkdir(output, { recursive: true });
for (const file of ["index.html", "styles.css", "transfer.js", "library.js", "view-state.js", "icons.js", "interactions.js", "brand.svg", "favicon-16.png"]) {
  await copyFile(new URL("../web/" + file, import.meta.url), new URL(file, output));
}
