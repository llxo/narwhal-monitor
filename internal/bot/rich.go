package bot

import tele "gopkg.in/telebot.v4"

// sendRichMsg 发送富文本消息并返回发送结果。
func sendRichMsg(c tele.Context, htmlContent string, opts ...interface{}) (*tele.Message, error) {
	return c.Bot().Send(c.Chat(), &tele.InputRichMessage{HTML: htmlContent}, opts...)
}

// sendRich 发送富文本消息。
func sendRich(c tele.Context, htmlContent string, opts ...interface{}) error {
	_, err := sendRichMsg(c, htmlContent, opts...)
	return err
}

// sendRichNotice 发送单段富文本通知。
func sendRichNotice(c tele.Context, htmlContent string) error {
	return sendRich(c, "<p>"+htmlContent+"</p>")
}

// editRich 原地编辑富文本消息。
func editRich(c tele.Context, htmlContent string, opts ...interface{}) error {
	return c.Edit(&tele.InputRichMessage{HTML: htmlContent}, opts...)
}

// sendRichTo 向指定会话发送富文本消息。
func sendRichTo(b tele.API, to tele.Recipient, htmlContent string, opts ...interface{}) error {
	_, err := b.Send(to, &tele.InputRichMessage{HTML: htmlContent}, opts...)
	return err
}
