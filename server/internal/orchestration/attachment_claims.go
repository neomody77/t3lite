package orchestration

import "errors"

// Claims run inside Store.Update, after receipt lookup. Keep the original command
// intact so retries hash the same input even after the upload has been released.
func (e *Engine) claimAttachments(cmd Object, rollback *[]func() error) (Object, error) {
	if e.ClaimAttachment == nil {
		return cmd, nil
	}
	kind := Text(cmd["type"])
	switch kind {
	case "thread.create":
		if len(Arr(Obj(cmd["initialMessage"])["attachments"])) == 0 {
			return cmd, nil
		}
	case "message.dispatch", "queued-run.edit":
		if len(Arr(cmd["attachments"])) == 0 {
			return cmd, nil
		}
	case "runtime-request.respond":
		if len(Obj(cmd["attachmentsByQuestionId"])) == 0 {
			return cmd, nil
		}
	default:
		return cmd, nil
	}
	cmd = Obj(cloneAny(cmd))
	message := cmd
	if kind == "thread.create" {
		message = Obj(cmd["initialMessage"])
	}
	ids := map[string]string{}
	claim := func(files []any) error {
		seen := map[string]bool{}
		for _, v := range files {
			file := Obj(v)
			id := Text(file["id"])
			if id == "" || seen[id] {
				return errors.New("invalid or duplicate attachment id")
			}
			seen[id] = true
			if _, ok := ids[id]; !ok {
				final, undo, err := e.ClaimAttachment(Text(cmd["threadId"]), id)
				if err != nil {
					return err
				}
				if undo != nil {
					*rollback = append(*rollback, undo)
				}
				ids[id] = final
			}
			file["id"] = ids[id]
		}
		return nil
	}
	if kind == "runtime-request.respond" {
		for _, files := range Obj(cmd["attachmentsByQuestionId"]) {
			if err := claim(Arr(files)); err != nil {
				return nil, err
			}
		}
		return cmd, nil
	}
	if err := claim(Arr(message["attachments"])); err != nil {
		return nil, err
	}
	for _, v := range Arr(Obj(message["context"])["records"]) {
		record := Obj(v)
		if final, ok := ids[Text(record["attachmentId"])]; ok {
			record["attachmentId"] = final
		}
	}
	return cmd, nil
}
