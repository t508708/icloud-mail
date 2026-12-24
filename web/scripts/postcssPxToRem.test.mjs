import assert from "node:assert/strict";
import test from "node:test";
import postcss from "postcss";
import postcssPxToRem from "./postcssPxToRem.mjs";

function convert(css, options) {
  return postcss([postcssPxToRem(options)]).process(css, { from: undefined }).css;
}

test("scales shorthand, negative offsets and fractional values once", () => {
  const css = ".box{padding:8px 16px 4px;margin:-2px auto;box-shadow:0px 3px 11.25px #000;border-radius:12px}";
  const output = ".box{padding:0.5rem 1rem 0.25rem;margin:-0.125rem auto;box-shadow:0px 0.1875rem 0.7031rem #000;border-radius:0.75rem}";
  assert.equal(convert(css), output);
  assert.equal(convert(output), output);
  assert.equal(convert("a{margin:2px 5px}", { rootValue: 10, minPixelValue: 2 }), "a{margin:2px 0.5rem}");
});

test("scales Element Plus tokens and switch calc without changing identifiers", () => {
  assert.equal(
    convert(":root{--el-component-size:32px;--el-font-size-base:14px;--sidebar-width:214px;--admin-topbar-sticky-offset:68px}"),
    ":root{--el-component-size:2rem;--el-font-size-base:0.875rem;--sidebar-width:13.375rem;--admin-topbar-sticky-offset:4.25rem}",
  );
  assert.equal(
    convert(".el-switch.is-checked .el-switch__action{left:calc(100% - 17px);top:calc(var(--size-16px, 20px) + -4px)}"),
    ".el-switch.is-checked .el-switch__action{left:calc(100% - 1.0625rem);top:calc(var(--size-16px, 1.25rem) + -0.25rem)}",
  );
});

test("root font sizes stay absolute; descendants and other declarations scale", () => {
  for (const selector of ["html", ":root", "html[data-ui-density=compact]", "html.dark", "html:not([data-ui-density])"]) {
    assert.equal(convert(selector + "{font-size:13.2px;padding:8px}"), selector + "{font-size:13.2px;padding:0.5rem}");
  }
  assert.equal(convert("html .label,:root > .text{font-size:12px}"), "html .label,:root > .text{font-size:0.75rem}");
});

test("glass radii stay absolute even inside complex filters", () => {
  const props = "--lg-blur-base:20px;--frosted-depth:7px;--refract:8px;backdrop-filter:blur(var(--lg-blur, calc(12px + 2px)))";
  assert.equal(
    convert("a{" + props + ";filter:blur(6px) drop-shadow(4px 8px 2px red)}"),
    "a{" + props + ";filter:blur(6px) drop-shadow(0.25rem 0.5rem 0.125rem red)}",
  );
});

test("hairlines and typed zero lengths keep their units", () => {
  const css = "a{top:var(--_top-stop, 0px);margin:0.5px 1px 1.5px -1.5px;border:1px solid}";
  assert.equal(convert(css), css);
});

test("ignores strings, URLs, data and env with nested fallback", () => {
  const literal = "content:'8px' \"12px\";--data:data:image/svg+xml,32px;background:url('a)8px.svg') url(data:image/svg+xml,12px)";
  assert.equal(
    convert("a{" + literal + ";padding:env(safe-area-inset-top, var(--x, 16px)) 8px}"),
    "a{" + literal + ";padding:env(safe-area-inset-top, var(--x, 16px)) 0.5rem}",
  );
});

test("at-rule conditions retain pixels; ignore comment affects one declaration", () => {
  const rules = "@media(min-width:901px){@container (width > 640px){@supports (height:12px){";
  assert.equal(
    convert(rules + "a{/* px-to-rem-ignore */width:32px;height:64px}}}}"),
    rules + "a{/* px-to-rem-ignore */width:32px;height:4rem}}}}",
  );
});
