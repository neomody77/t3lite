import {
  scopeThreadRef,
  scopedThreadKey,
  scopeProjectRef,
} from "@t3tools/client-runtime/environment";
import { CommandId, EnvironmentId, MessageId, ProjectId, ThreadId } from "@t3tools/contracts";
import { expect, it, vi } from "vite-plus/test";
import {
  COMPOSER_DRAFT_STORAGE_KEY,
  DraftId,
  matchingComposerSend,
  stageComposerSend,
  useComposerDraftStore,
} from "../../composerDraftStore";
import { prepareComposerImageFiles } from "../../lib/composerImageFiles";
import { serializeComposerImages } from "./composerImagePersistence";

it.each([true, false])(
  "commits a 10 MiB image and restores its pending send (new thread: %s)",
  async (fresh) => {
    const environmentId = EnvironmentId.make("env");
    const thread = scopeThreadRef(environmentId, ThreadId.make(`thread-${fresh}`));
    const target = fresh ? DraftId.make("new-draft") : thread;
    const store = useComposerDraftStore.getState();
    if (typeof target === "string") {
      store.setProjectDraftThreadId(
        scopeProjectRef(environmentId, ProjectId.make("project")),
        target,
        { threadId: thread.threadId },
      );
    }
    const file = new File([new Uint8Array(10 * 1024 * 1024).fill(19)], "large.png", {
      type: "image/png",
    });
    const image = {
      id: `image-${fresh}`,
      type: "image" as const,
      name: file.name,
      file,
      sizeBytes: file.size,
      mimeType: file.type,
      previewUrl: URL.createObjectURL(file),
    };
    const identity = {
      threadKey: scopedThreadKey(thread),
      messageId: MessageId.make(`message-${fresh}`),
      commandId: CommandId.make(`command-${fresh}`),
      createdAt: "2026-03-13T12:00:00.000Z",
    };
    store.setPrompt(target, "inspect");
    store.addImages(target, [image]);
    store.setFileUpload(target, image.id, environmentId, "already-uploaded");
    const draft = store.getComposerDraft(target)!;
    const [saved, concurrent] = await Promise.all([
      serializeComposerImages(draft.images, []),
      serializeComposerImages(draft.images, []),
    ]);
    expect(saved[0]?.fileKey).toBeTruthy();
    expect(saved).toEqual(concurrent);
    const blocked = vi.spyOn(indexedDB, "open").mockImplementation(() => {
      throw new DOMException("storage disabled", "SecurityError");
    });
    try {
      const unverified = await serializeComposerImages(draft.images, saved, {
        verifyBeforeSend: true,
      });
      expect(
        stageComposerSend(target, identity, { ...draft, persistedAttachments: unverified }),
      ).toBe(false);
      expect(store.getComposerDraft(target)).toBe(draft);
    } finally {
      blocked.mockRestore();
    }
    const confirmed = await serializeComposerImages(draft.images, saved, {
      verifyBeforeSend: true,
    });
    expect(
      stageComposerSend(target, identity, {
        ...draft,
        images: [image],
        persistedAttachments: confirmed,
      }),
    ).toBe(true);
    const text = localStorage.getItem(COMPOSER_DRAFT_STORAGE_KEY)!;
    expect(text.length).toBeLessThan(10000);
    expect(text).not.toContain("base64");
    await prepareComposerImageFiles();
    await useComposerDraftStore.persist.rehydrate();
    const recovered = store.getComposerDraft(target)!;
    expect(matchingComposerSend(recovered)).toEqual(identity);
    const restored = recovered.images[0]!;
    expect(restored.uploadedAttachmentId).toBe("already-uploaded");
    expect(restored.uploadEnvironmentId).toBe(environmentId);
    expect(restored.previewUrl).toMatch(/^blob:/);
    expect(restored.file.size).toBe(file.size);
    expect(new Uint8Array(await restored.file.slice(-1).arrayBuffer())[0]).toBe(19);
    expect(await serializeComposerImages(recovered.images, [])).toMatchObject([
      { fileKey: saved[0]!.fileKey },
    ]);
    store.clearComposerContent(target);
    URL.revokeObjectURL(image.previewUrl);
    URL.revokeObjectURL(restored.previewUrl);
  },
);
