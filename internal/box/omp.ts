// Tells abgen's panel what this omp is doing, in one word in the tab's folder.
import { rmSync, writeFileSync } from "node:fs";

export default function (omp) {
  const file = process.env.ABGEN_TAB && process.env.ABGEN_TAB + "/state";
  if (!file) return;
  // omp's own helpers have no screen. What they do is a part of the work.
  const on = (event, word) => omp.on(event, (e, ctx) => {
    const say = ctx?.hasUI !== false && word(e);
    try {
      if (say) writeFileSync(file, say + "\n");
    } catch { /* the tab was closed */ }
  });
  on("agent_start", () => "working");
  on("tool_approval_requested", () => "asking");
  on("tool_approval_resolved", () => "working");
  on("tool_execution_start", (e) => e.toolName === "ask" && "asking");
  on("tool_result", () => "working");
  on("agent_end", (e) => !e.willContinue && "waiting");
  omp.on("session_shutdown", (_, ctx) => { if (ctx?.hasUI !== false) rmSync(file, { force: true }); });
}
