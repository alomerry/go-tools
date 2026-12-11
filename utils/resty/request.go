package resty

import (
	"github.com/alomerry/go-tools/components/dog"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/go-resty/resty/v2"
)

func DefaultRequestMiddleware(client *resty.Client, req *resty.Request) error {
	// 从 context 获取额外参数。
	// 注意：不在此处按 ctx deadline 调 client.SetTimeout——client 为共享单例，
	// 每请求写共享字段是 data race 且互相覆盖；请求已 SetContext，deadline
	// 由底层传输天然遵守。
	if ctx := req.Context(); ctx != nil {
		// 处理自定义 headers
		if headers, ok := ctx.Value(cons.CtxKeyHeaders).(map[string]string); ok {
			for k, v := range headers {
				req.SetHeader(k, v)
			}
		}
	}

	_, ctx := dog.NewTransactionWithCtx(req.Context(), "URL", req.URL)
	req.SetContext(ctx)

	return nil
}

func DefaultResponseMiddleware(client *resty.Client, resp *resty.Response) error {
	tx := dog.TransactionFromCtx(resp.Request.Context())
	if tx == nil {
		return nil
	}

	if resp.StatusCode() >= 400 {
		tx.SetStatus(dog.ERROR)
		tx.AddData("status", resp.Status())
	} else {
		tx.SetStatus(dog.SUCCESS)
	}

	tx.Complete()
	return nil
}
