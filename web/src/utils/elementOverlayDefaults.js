import { ElDialog, ElDrawer } from "element-plus/es";

/**
 * Enforce top-level body Teleport by default on Element Plus modal overlays.
 *
 * Liquid Glass panels apply CSS `backdrop-filter` and `isolation: isolate`, which
 * per CSS Filter Effects Level 2 create a new containing block for `position: fixed`
 * descendants. Without `append-to-body`, `<el-dialog>` / `<el-drawer>` mounted inside
 * a glass surface get trapped and clipped inside that panel's bounding box.
 *
 * Callers may still opt out explicitly via `:append-to-body="false"`.
 */
export function applyGlobalOverlayDefaults(components = [ElDialog, ElDrawer]) {
  let patched = 0;
  for (const comp of components) {
    if (!comp?.props || Object.isFrozen(comp.props)) continue;
    const prev = comp.props.appendToBody;
    if (prev && typeof prev === "object" && !Array.isArray(prev)) {
      comp.props.appendToBody = { ...prev, type: prev.type || Boolean, default: true };
    } else {
      comp.props.appendToBody = { type: Boolean, default: true };
    }
    patched += 1;
  }
  return patched;
}
