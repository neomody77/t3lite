export function formatThreadErrorCopy(text: string, threadId?: string | null): string {
  const id = threadId?.trim();
  if (!text || !id || /[\s/?#@=]/.test(id) || /^[ \t]*threadId:[ \t]*\S/im.test(text)) return text;
  return `${text}\nthreadId: ${id}`;
}
