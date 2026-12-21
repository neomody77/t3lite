export interface Stream {
  read(): Promise<Uint8Array | null>;
  write(value: Uint8Array): Promise<void>;
  close(): void;
}

export interface BusinessStream extends Stream {
  dialPort(port: number): Promise<Stream>;
  openPacketPath(send: (packet: Uint8Array) => boolean): {
    receive(packet: Uint8Array): boolean;
    setRelayBudget(rate: number, burst: number): boolean;
    close(): void;
  } | null;
}

type Dial = (options: { addr: string; port: number }) => Promise<BusinessStream>;
const runtime = globalThis as typeof globalThis & {
  Go?: new () => {
    importObject: WebAssembly.Imports;
    run(instance: WebAssembly.Instance): Promise<void>;
  };
  tailcatDial?: Dial;
};
let loading: Promise<Dial> | undefined;
let installed: Promise<void> | undefined;

function installGo() {
  return new Promise<void>((resolve, reject) => {
    const script = document.createElement("script");
    script.src = new URL("/rtc/wasm_exec.js", location.origin).href;
    script.async = true;
    script.onload = () => {
      script.remove();
      if (typeof runtime.Go === "function") resolve();
      else reject(new Error("Missing Go runtime"));
    };
    script.onerror = () => {
      script.remove();
      reject(new Error("Unavailable Go runtime"));
    };
    document.head.append(script);
  });
}

// Never start Go or hit the network on the strength of a previous session.
// The static URL is unversioned, so still revalidate after authorization.
let prepared: { tag: string; module: Promise<WebAssembly.Module | undefined> } | undefined;
export function prepareCachedTailcat() {
  if (typeof WebAssembly.compileStreaming !== "function") return;
  void fetch("/rtc/tailcat.wasm", {
    mode: "same-origin",
    redirect: "error",
    cache: "only-if-cached",
  })
    .then((response) => {
      const tag = response.headers.get("etag");
      if (loading || !response.ok || !tag?.startsWith('"')) return;
      prepared = { tag, module: WebAssembly.compileStreaming(response).catch(() => undefined) };
    })
    .catch(() => {});
}

// A reset while streaming the WASM body rejects with TypeError even after HTTP 200.
// Retry only the static GET, once, before starting Go or opening a business session.
async function instantiate(imports: WebAssembly.Imports) {
  const cached = prepared;
  prepared = undefined;
  for (let attempt = 0; ; attempt++) {
    try {
      const response = await fetch("/rtc/tailcat.wasm", {
        mode: "same-origin",
        redirect: "error",
        ...(attempt ? { cache: "reload" as const } : {}),
      });
      if (!response.ok) throw new Error("Unavailable Tailcat runtime");
      const module =
        !attempt && cached && response.headers.get("etag") === cached.tag && (await cached.module);
      if (module) {
        void response.body?.cancel().catch(() => {});
        return { instance: await WebAssembly.instantiate(module, imports) };
      }
      return typeof WebAssembly.instantiateStreaming === "function" &&
        response.headers.get("content-type")?.split(";")[0] === "application/wasm"
        ? await WebAssembly.instantiateStreaming(response, imports)
        : await WebAssembly.instantiate(await response.arrayBuffer(), imports);
    } catch (error) {
      if (attempt !== 0 || !(error instanceof TypeError) || navigator.onLine === false) throw error;
    }
  }
}

// openPacketPath requires synchronous RTCDataChannel admission and budget decisions.
// Keep one Go runtime in the same realm as the peer connection, across reconnects.
async function load(): Promise<Dial> {
  installed ??= installGo().catch(() => {
    installed = undefined;
    throw new Error("Unavailable Go runtime");
  });
  await installed;
  const go = new runtime.Go!();
  const { instance } = await instantiate(go.importObject);
  // Go registers the dialer synchronously before its first suspension. Never
  // forward a Go error (which can contain addresses) to a console or caller.
  delete runtime.tailcatDial;
  const exit = () => {
    loading = undefined;
  };
  void go.run(instance).then(exit, exit);
  const dial = Reflect.get(runtime, "tailcatDial") as Dial | undefined;
  if (typeof dial !== "function") throw new Error("Missing Tailcat dialer");
  return dial;
}

export function loadTailcat() {
  return (loading ??= load().catch(() => {
    loading = undefined;
    throw new Error("Tailcat unavailable");
  }));
}
