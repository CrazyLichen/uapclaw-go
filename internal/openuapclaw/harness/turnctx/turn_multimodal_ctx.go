package turnctx

import (
	"context"
)

// turnMultimodalImageFilesKey 本轮图片附件 ctx 键（raw dict 列表）。
type turnMultimodalImageFilesKey struct{}

// WithTurnMultimodalImageFiles 把本轮图片附件 raw 清单写入 turn ctx。
// Python: set_current_multimodal_image_files(files)（interface_deep.py:18409）。
func WithTurnMultimodalImageFiles(ctx context.Context, files []map[string]any) context.Context {
	return context.WithValue(ctx, turnMultimodalImageFilesKey{}, files)
}

// TurnMultimodalImageFilesFromContext 读回本轮图片附件 raw 清单；无则 nil。
// Python: current_multimodal_image_files()（interface_deep.py:18410）。
func TurnMultimodalImageFilesFromContext(ctx context.Context) []map[string]any {
	if ctx == nil {
		return nil
	}
	files, _ := ctx.Value(turnMultimodalImageFilesKey{}).([]map[string]any)
	return files
}

// PopTurnMultimodalImageFiles 从 inputs 弹出图片附件清单（存在性无关）。
// Python: inputs.pop("_multimodal_image_files", None)（interface_deep.py:18412）。
// 返回 raw dict 列表；inputs 中可能出现 []map[string]any（适配器直塞）或
// []any（JSON 往返），两种形态统一归一。
func PopTurnMultimodalImageFiles(inputs map[string]any) []map[string]any {
	raw, ok := inputs["_multimodal_image_files"]
	if !ok || raw == nil {
		return nil
	}
	delete(inputs, "_multimodal_image_files")
	switch v := raw.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}
