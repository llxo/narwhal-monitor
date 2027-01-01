package bot

import tele "gopkg.in/telebot.v4"

// sendRichMsg 发送富文本消息并返回发送结果。
func sendRichMsg(c tele.Context, htmlContent string) (*tele.Message, error) {
	return c.Bot().Send(c.Chat(), &tele.InputRichMessage{HTML: htmlContent})
}

// sendRich 发送富文本消息。
func sendRich(c tele.Context, htmlContent string) error {
	_, err := sendRichMsg(c, htmlContent)
	return err
}

// sendRichNotice 发送单段富文本通知。
func sendRichNotice(c tele.Context, htmlContent string) error {
	return sendRich(c, "<p>"+htmlContent+"</p>")
}

// sendRichTo 向指定会话发送富文本消息。
func sendRichTo(b tele.API, to tele.Recipient, htmlContent string) error {
	_, err := b.Send(to, &tele.InputRichMessage{HTML: htmlContent})
	return err
}
