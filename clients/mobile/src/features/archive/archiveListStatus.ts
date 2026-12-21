export function archiveListStatus(input: {
  readonly groupCount: number;
  readonly isLoading: boolean;
  readonly error: string | null;
}): "content" | "loading" | "error" | "empty" {
  if (input.groupCount > 0) return "content";
  if (input.error !== null) return "error";
  return input.isLoading ? "loading" : "empty";
}
