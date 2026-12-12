// core foundation/llm.Model → SymphonyLLM 薄适配器（拍板③随 16.3 落）。
//
// 对应 Python 语义：symphony/interfaces/llm.py 的 Model Protocol 由 core Model
// 天然实现；Go 侧接口签名差异（ctx/Options）由本适配器桥接。
// 首消费方：OntologyMatcher（16.3）。16.1 spec「SymphonyLLM 适配器 ⤵️16.3/16.5
// 首消费批」登记的本批兑现件。
package symphony

import (
	"context"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CoreModelSymphonyLLM core Model 的 SymphonyLLM 适配器。
type CoreModelSymphonyLLM struct {
	// model core 模型客户端
	model *corellm.Model
}

// NewCoreModelSymphonyLLM 构造适配器。
func NewCoreModelSymphonyLLM(model *corellm.Model) *CoreModelSymphonyLLM {
	return &CoreModelSymphonyLLM{model: model}
}

// CoreModel 暴露内包的 core Model（orchmodel.ModelIdentity duck-typing 消费；
// 对齐 Python model_identity(self.model) 直接访问对象属性的能力）。
func (a *CoreModelSymphonyLLM) CoreModel() *corellm.Model {
	return a.model
}

// Invoke 委托 core Model.Invoke（对齐 llm.py Protocol：messages 双形态 + options）。
func (a *CoreModelSymphonyLLM) Invoke(ctx context.Context, messages interfaces.SymphonyMessages, options *interfaces.InvokeOptions) (any, error) {
	var params model_clients.MessagesParam
	if messages.IsText {
		params = model_clients.NewMessagesParam(schema.NewUserMessage(messages.Text))
	} else {
		params = model_clients.NewDictsMessagesParam(messages.Items)
	}
	var opts []model_clients.InvokeOption
	if options != nil {
		if options.Temperature != nil {
			opts = append(opts, model_clients.WithInvokeTemperature(*options.Temperature))
		}
		if options.MaxTokens != nil {
			opts = append(opts, model_clients.WithInvokeMaxTokens(int(*options.MaxTokens)))
		}
		if options.Timeout != nil {
			opts = append(opts, model_clients.WithInvokeTimeout(*options.Timeout))
		}
	}
	response, err := a.model.Invoke(ctx, params, opts...)
	if err != nil {
		return nil, err
	}
	return response, nil
}

// 编译期断言：适配器满足 SymphonyLLM。
var _ interfaces.SymphonyLLM = (*CoreModelSymphonyLLM)(nil)
