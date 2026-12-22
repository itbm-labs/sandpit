// ESLint rules of the front end. The app must never show untrusted content
// as HTML or in a frame, so the rules below ban the ways that put HTML or a
// frame into the page. src/lib/lint.test.ts checks that each rule works.
import js from "@eslint/js";
import { defineConfig, globalIgnores } from "eslint/config";
import reactHooks from "eslint-plugin-react-hooks";
import globals from "globals";
import tseslint from "typescript-eslint";

const htmlMessage =
  "Do not put HTML into the page. Show text with React text nodes and <Untrusted>.";
const frameMessage = "Do not use frames or embedded objects. The app never shows content in a frame.";

// unsafeSyntax are the AST patterns that put HTML or a frame into the page.
export const unsafeSyntax = [
  { selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']", message: htmlMessage },
  { selector: "Property[key.name='__html']", message: htmlMessage },
  { selector: "Property[key.value='__html']", message: htmlMessage },
  { selector: "JSXAttribute[name.name=/^(srcDoc|srcdoc)$/]", message: frameMessage },
  {
    selector: "JSXOpeningElement[name.name=/^(iframe|frame|frameset|embed|object|portal|webview)$/]",
    message: frameMessage,
  },
  {
    selector: "CallExpression[callee.property.name='createElement'][arguments.0.value=/^(iframe|frame|frameset|embed|object|portal|webview)$/i]",
    message: frameMessage,
  },
  { selector: "MemberExpression[property.name=/^(innerHTML|outerHTML)$/]", message: htmlMessage },
  { selector: "MemberExpression[property.value=/^(innerHTML|outerHTML)$/]", message: htmlMessage },
  {
    selector: "CallExpression[callee.property.name=/^(insertAdjacentHTML|createContextualFragment|parseFromString|setHTMLUnsafe)$/]",
    message: htmlMessage,
  },
  {
    selector: "CallExpression[callee.object.name='document'][callee.property.name=/^(write|writeln)$/]",
    message: htmlMessage,
  },
  {
    selector: "CallExpression[callee.object.name='window'][callee.property.name='open']",
    message: "Do not open windows from the page. Use AppService.OpenURL, which asks the user first.",
  },
  {
    // no-restricted-imports does not see a dynamic import, which can reach
    // the Browser and Clipboard parts of the runtime.
    selector: "ImportExpression[source.value='@wailsio/runtime']",
    message: "Import the runtime with a static import of the parts that you need.",
  },
];

export default defineConfig([
  globalIgnores(["dist/", "dist-mock/", "node_modules/", "test-results/", "playwright-report/", "src/bindings/"]),
  js.configs.recommended,
  tseslint.configs.recommended,
  {
    files: ["**/*.{ts,tsx,js}"],
    languageOptions: {
      ecmaVersion: 2023,
      sourceType: "module",
      globals: { ...globals.browser },
      parserOptions: { ecmaFeatures: { jsx: true } },
    },
    plugins: { "react-hooks": reactHooks },
    rules: {
      "react-hooks/rules-of-hooks": "error",
      "react-hooks/exhaustive-deps": "error",
      "no-restricted-syntax": ["error", ...unsafeSyntax],
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "@wailsio/runtime",
              importNames: ["Browser", "Clipboard", "WML"],
              message: "Use the bound services. AppService.OpenURL asks the user before it opens a URL.",
            },
          ],
        },
      ],
      "no-eval": "error",
      "no-implied-eval": "error",
      "no-new-func": "error",
      "no-script-url": "error",
      "@typescript-eslint/no-unused-vars": ["error", { argsIgnorePattern: "^_", varsIgnorePattern: "^_" }],
    },
  },
  {
    files: ["*.config.{ts,js}", "e2e/**/*.ts", "src/**/*.test.{ts,tsx}"],
    languageOptions: { globals: { ...globals.node } },
  },
]);
