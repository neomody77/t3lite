export interface ThreadBoardMessage {
  readonly threadId: string;
  readonly seq: number;
  readonly id: string;
  readonly sender: string;
  readonly mentions?: ReadonlyArray<string>;
  readonly text: string;
  readonly group?: string;
  readonly createdAt: string;
}

export interface ThreadBoardResponse {
  readonly threadId: string;
  readonly messages: ReadonlyArray<ThreadBoardMessage>;
}

type BoardReader = (input: {
  readonly threadId: string;
  readonly afterSeq?: number;
  readonly limit?: number;
}) => Promise<ThreadBoardResponse>;

const readers = new Map<string, BoardReader>();

export function bindThreadBoardReader(environmentId: string, reader: BoardReader): () => void {
  readers.set(environmentId, reader);
  return () => {
    if (readers.get(environmentId) === reader) {
      readers.delete(environmentId);
    }
  };
}

export function readThreadBoard(
  environmentId: string,
  input: { readonly threadId: string; readonly afterSeq?: number; readonly limit?: number },
): Promise<ThreadBoardResponse> {
  const reader = readers.get(environmentId);
  if (!reader) {
    return Promise.reject(new Error("Environment is not connected."));
  }
  return reader(input);
}
