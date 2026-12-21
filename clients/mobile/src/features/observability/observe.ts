// Keep the settings API inert without loading a native crash-reporting SDK.
export const crashReportingAvailable = false;

export async function setCrashReportsEnabled(_enabled: boolean): Promise<void> {}
