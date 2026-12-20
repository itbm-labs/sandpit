// The ESLint rules of the TypeScript SDK. The generated code in
// src/generated is not checked.
import js from "@eslint/js";
import { defineConfig, globalIgnores } from "eslint/config";
import globals from "globals";
import tseslint from "typescript-eslint";

export default defineConfig(
  globalIgnores(["dist/", "node_modules/", "src/generated/"]),
  js.configs.recommended,
  tseslint.configs.recommended,
  {
    languageOptions: {
      ecmaVersion: 2023,
      sourceType: "module",
      globals: globals.node,
    },
    rules: {
      "no-restricted-syntax": [
        "error",
        {
          selector: "CallExpression[callee.object.name='console']",
          message: "The SDK does not write logs: a log can show a token or guest data.",
        },
      ],
    },
  },
  {
    files: ["test/**", "scripts/**"],
    rules: { "no-restricted-syntax": "off" },
  },
);
