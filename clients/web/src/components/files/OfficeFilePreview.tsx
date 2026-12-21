import { lazy, Suspense, type ComponentProps } from "react";

import { FileSurfaceLoading } from "./fileSurfaceChrome";

const OfficeViewer = lazy(() => import("./OfficeViewer"));

export function OfficeFilePreview(props: ComponentProps<typeof OfficeViewer>) {
  return (
    <Suspense fallback={<FileSurfaceLoading />}>
      <OfficeViewer key={JSON.stringify([props.src, props.kind, props.sizeBytes])} {...props} />
    </Suspense>
  );
}
