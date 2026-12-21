export const MOBILE_APP_IDENTITIES = {
  development: {
    appName: "t3lite Dev",
    scheme: "t3lite-dev",
    iosBundleIdentifier: "cc.shdev.t3lite.dev",
    androidPackage: "cc.shdev.t3lite.dev",
  },
  preview: {
    appName: "t3lite Preview",
    scheme: "t3lite-preview",
    iosBundleIdentifier: "cc.shdev.t3lite.preview",
    androidPackage: "cc.shdev.t3lite.preview",
  },
  production: {
    appName: "t3lite",
    scheme: "t3lite",
    iosBundleIdentifier: "cc.shdev.t3lite",
    androidPackage: "cc.shdev.t3lite",
  },
} as const;

export type MobileAppVariant = keyof typeof MOBILE_APP_IDENTITIES;
