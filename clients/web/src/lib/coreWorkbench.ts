// Git and simulator management belong to CLI tools in this workbench.
export const builtinGitEnabled: boolean = false;
export const devicePanelEnabled: boolean = false;
export const hostedBrowserEnabled: boolean = false;

export const retiredWorkbenchCommands: ReadonlySet<string> = new Set([
  "diff.toggle",
  "preview.toggle",
  "composer.branch",
]);
