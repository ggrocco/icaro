// Mutation testing for the web UI (StrykerJS on the Vitest runner, ADR 0059). `npm run mutation`
// mutates every source file; CI passes --mutate with only the files a pull request changed
// (hack/mutation-changed-web.sh). MUTATION_BREAK sets the score below which the run fails;
// unset, the run only reports.
const breakAt = process.env.MUTATION_BREAK ? Number(process.env.MUTATION_BREAK) : null;

/** @type {import('@stryker-mutator/api/core').PartialStrykerOptions} */
export default {
  packageManager: "npm",
  testRunner: "vitest",
  plugins: ["@stryker-mutator/vitest-runner"],
  mutate: ["src/**/*.{ts,tsx}", "!src/**/*.test.{ts,tsx}", "!src/main.tsx"],
  // Only the tests that cover a mutant run against it.
  coverageAnalysis: "perTest",
  reporters: ["clear-text", "progress", "html"],
  htmlReporter: { fileName: "reports/mutation/index.html" },
  thresholds: { high: 80, low: 60, break: breakAt },
  tempDirName: ".stryker-tmp",
  // Stryker rewrites the tsconfig's `extends` and `references` that point out of its sandbox, using
  // the TypeScript JS API, which TypeScript 7 no longer ships (the run fails with
  // "ts.parseConfigFileTextToJson is not a function"). Ours has neither, so it names a file that
  // does not exist, which skips the rewrite.
  tsconfigFile: "no-tsconfig-rewrite.json",
};
