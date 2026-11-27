// Decide whether a paste carries files to upload or text for the terminal.
// Office apps put both a picture and the text on the clipboard; text wins
// there. A screenshot, or a file copied in Finder/Explorer, has no text (or
// only the file name) and is uploaded.
export function pasteFiles(data: DataTransfer | null): File[] {
  if (!data) return [];
  const files = Array.from(data.files ?? []);
  if (files.length === 0) {
    for (const item of Array.from(data.items ?? [])) {
      const file = item.kind === "file" ? item.getAsFile() : null;
      if (file) files.push(file);
    }
  }
  if (files.length === 0) return [];
  const text = (data.getData("text/plain") ?? "").trim();
  if (text === "" || files.some((file) => file.name === text)) return files;
  return [];
}

// insertPaths turns uploaded paths into terminal input. Safe paths remain
// unquoted so CLI tools recognize attachments directly; paths containing spaces
// or shell metacharacters (for example Windows user profiles with spaces) are
// single-quoted so the shell does not split them into broken arguments.
const safePathPattern = /^[A-Za-z0-9._/\\:-]+$/;

function quotePath(path: string): string {
  if (safePathPattern.test(path)) return path;
  const isWindows = /^[A-Za-z]:\\/.test(path) || path.includes("\\");
  if (isWindows) return `'${path.replaceAll("'", "''")}'`;
  return `'${path.replaceAll("'", `'\\''`)}'`;
}

export function insertPaths(paths: string[], bracketed: boolean): string {
  const text = paths.map(quotePath).join(" ") + " ";
  return bracketed ? `\x1b[200~${text}\x1b[201~` : text;
}

// copyText copies text to the clipboard, falling back safely on non-HTTPS LAN
// origins where navigator.clipboard is undefined.
export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to legacy textarea fallback when clipboard API rejects.
    }
  }
  if (typeof document === "undefined") return false;
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  area.style.pointerEvents = "none";
  document.body.appendChild(area);
  area.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  } finally {
    area.remove();
  }
  return ok;
}
