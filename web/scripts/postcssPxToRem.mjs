// Match strings and comments before parentheses so their contents never change depth.
const tokens = /"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|\/\*[\s\S]*?\*\/|\\[\s\S]|(?<![\w-])(?:url|env|blur)\(|[()]|(?<![\w-])data:[^\s)]*|(?<![\w.#-])[+-]?(?:\d*\.)?\d+(?:e[+-]?\d+)?px(?![\w-])/gi;
const rootSelector = /^(?:html\b|:root\b)(?:[.#:][\w-]+(?:\([^)]*\))?|\[[^\]]*\])*$/i;

export default function postcssPxToRem(options = {}) {
  const { rootValue = 16, minPixelValue = 1.5 } = options;
  return {
    postcssPlugin: "icloud-px-to-rem",
    Declaration(decl) {
      if (!/px/i.test(decl.value) || /blur|frosted|refract/i.test(decl.prop)) return;
      if (decl.prop.toLowerCase() === "font-size" &&
          decl.parent.selectors?.some((selector) => rootSelector.test(selector.trim()))) return;
      const previous = decl.prev();
      if (previous?.type === "comment" && previous.text.trim() === "px-to-rem-ignore") return;
      if (/\/\*\s*px-to-rem-ignore\s*\*\//.test(decl.raws.value?.raw ?? decl.value)) return;

      let protectedDepth = 0;
      const value = decl.value.replace(tokens, (token) => {
        if ((protectedDepth && token === "(") || /^(?:url|env|blur)\($/i.test(token)) {
          protectedDepth++;
        } else if (protectedDepth && token === ")") {
          protectedDepth--;
        } else if (!protectedDepth && /^[+\-.\d]/.test(token)) {
          const px = parseFloat(token);
          if (Math.abs(px) > minPixelValue) return Number((px / rootValue).toFixed(4)) + "rem";
        }
        return token;
      });
      if (value !== decl.value) decl.value = value;
    },
  };
}
