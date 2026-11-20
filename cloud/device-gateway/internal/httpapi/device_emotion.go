package httpapi

import (
	"regexp"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

const deviceEmotionClassificationMinScore = 3

var deviceEmotionMarkerPattern = regexp.MustCompile(`(?i)(?:表情|情绪|emoji|emotion|mood|expression)\s*[:：=]\s*([^\s\]\)）】}>》,，。;；]+)`)

type deviceEmotionRule struct {
	emotion string
	weight  int
	terms   []string
}

var deviceEmotionRules = []deviceEmotionRule{
	{emotion: "大笑", weight: 8, terms: []string{"哈哈哈", "笑死", "乐死", "太好笑", "笑喷", "绷不住", "laugh", "lol", "lmao"}},
	{emotion: "大笑", weight: 5, terms: []string{"哈哈", "嘿嘿", "大笑", "好笑", "逗乐", "笑出声", "有意思", "妙", "嘴贫", "开玩笑", "玩笑"}},
	{emotion: "开心", weight: 7, terms: []string{"太好了", "真棒", "漂亮", "恭喜", "好消息", "搞定", "顺利", "成功了", "可以了", "开心", "高兴", "happy", "cheerful"}},
	{emotion: "开心", weight: 4, terms: []string{"不错", "挺好", "很好", "放心", "没问题", "稳了", "喜欢", "赞", "棒", "妥", "收到", "明白了", "行", "成", "安排"}},
	{emotion: "开心", weight: 3, terms: []string{"好呀", "好嘞", "可以", "当然", "没事", "不慌", "别担心"}},
	{emotion: "撒娇", weight: 6, terms: []string{"好啦", "乖", "别急", "别慌", "宝贝", "可爱", "害羞", "温柔", "陪你", "摸摸", "cute", "shy", "love"}},
	{emotion: "撒娇", weight: 4, terms: []string{"娃娃", "小主", "别怕", "莫慌", "慢慢来", "来，", "坐下", "听我说", "不急", "交给我"}},
	{emotion: "伤心", weight: 8, terms: []string{"对不起", "抱歉", "遗憾", "可惜", "难过", "伤心", "委屈", "失落", "心疼", "糟糕", "sad", "upset", "crying"}},
	{emotion: "伤心", weight: 4, terms: []string{"辛苦", "不容易", "麻烦了", "没办法", "失败", "错误", "异常", "超时", "连不上", "没拿到", "找不到", "不稳定", "没回复"}},
	{emotion: "伤心", weight: 3, terms: []string{"问题", "风险", "堵住", "卡住", "拦截", "丢了", "坏了", "不太行"}},
	{emotion: "生气", weight: 8, terms: []string{"生气", "愤怒", "别吵", "讨厌", "太过分", "离谱", "荒唐", "别闹", "胡说", "angry"}},
	{emotion: "生气", weight: 5, terms: []string{"不行", "住手", "够了", "别这样", "不对劲", "不该", "危险", "严重", "禁止"}},
	{emotion: "休眠", weight: 8, terms: []string{"晚安", "睡觉", "困了", "休息", "打盹", "眯一会", "睡一觉", "sleep", "sleepy", "tired"}},
	{emotion: "休眠", weight: 4, terms: []string{"累", "疲惫", "熬", "明天", "夜里", "先歇", "缓一缓"}},
	{emotion: "等待", weight: 6, terms: []string{"我想想", "让我想想", "稍等", "等一下", "我看看", "让我看看", "思考", "琢磨", "查一下", "看看"}},
	{emotion: "等待", weight: 4, terms: []string{"为什么", "怎么回事", "哪里", "哪儿", "什么情况", "要不要", "是不是", "能不能", "thinking", "waiting"}},
	{emotion: "等待", weight: 3, terms: []string{"先确认", "确认一下", "分析", "定位", "排查", "检查", "看下", "看一下", "原因", "配置", "版本", "日志", "策略", "方案", "判断", "可能", "建议", "如果"}},
	{emotion: "聆听", weight: 7, terms: []string{"我在听", "你说", "继续说", "接着说", "听着呢", "聆听", "listening"}},
	{emotion: "聆听", weight: 4, terms: []string{"说吧", "讲吧", "再说说", "我听着", "嗯嗯", "然后呢"}},
}

var deviceEmotionPriority = []string{"大笑", "生气", "伤心", "撒娇", "开心", "休眠", "等待", "聆听", "说话"}

func deviceEmotionForSpeech(text string) string {
	emotion, _ := classifyDeviceEmotionForSpeech(text)
	return emotion
}

func (s *Session) setDeviceEmotionForSpeech(text, reason string) {
	emotion, source := classifyDeviceEmotionForSpeech(text)
	if source != "" {
		reason = reason + "." + source
	}
	// “说话” is a base interaction state derived from the device player. It
	// must not be sent through the temporary MCP emotion lease: that lease can
	// outlive a barge-in and visually pin the device in speaking even after the
	// player has stopped. Content expressions (开心、等待等) remain leases.
	if emotion == "说话" {
		if s != nil && s.server != nil {
			s.server.log(s.Context, "device_gateway.device_emotion.base_state_deferred", s.ID, map[string]any{
				"emotion": emotion, "reason": reason,
			})
		}
		return
	}
	s.setDeviceEmotionForPlayback(emotion, reason)
}

func (s *Session) markPresentationManagedTTS(deliveryID string) {
	deliveryID = strings.TrimSpace(deliveryID)
	if s == nil || deliveryID == "" {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	if s.presentationManagedTTS == nil {
		s.presentationManagedTTS = make(map[string]time.Time)
	}
	for id, createdAt := range s.presentationManagedTTS {
		if now.Sub(createdAt) > 5*time.Minute {
			delete(s.presentationManagedTTS, id)
		}
	}
	s.presentationManagedTTS[deliveryID] = now
	s.agentStateMu.Unlock()
}

func (s *Session) setDeviceEmotionForTTS(tts *agentv1.TtsText, reason string, terminal bool) {
	if s == nil || tts == nil {
		return
	}
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	s.agentStateMu.Lock()
	_, managed := s.presentationManagedTTS[deliveryID]
	if managed && terminal {
		delete(s.presentationManagedTTS, deliveryID)
	}
	s.agentStateMu.Unlock()
	if managed {
		if s.server != nil {
			s.server.trace(s.Context, "device_gateway.device_emotion.legacy_classifier_suppressed", s.ID, map[string]any{
				"delivery_id": deliveryID, "reason": reason,
			})
		}
		return
	}
	s.setDeviceEmotionForSpeech(tts.GetText(), reason)
}

func classifyDeviceEmotionForSpeech(text string) (string, string) {
	normalized := strings.ToLower(strings.TrimSpace(text))
	if normalized == "" {
		return "说话", "empty_fallback"
	}
	if explicit := deviceEmotionFromExplicitMarker(normalized); explicit != "" {
		return explicit, "explicit_marker"
	}
	if emoji := deviceEmotionFromEmoji(normalized); emoji != "" {
		return emoji, "emoji"
	}

	scores := map[string]int{}
	for _, rule := range deviceEmotionRules {
		for _, term := range rule.terms {
			if strings.Contains(normalized, strings.ToLower(term)) {
				scores[rule.emotion] += rule.weight
			}
		}
	}
	applyDeviceEmotionHeuristics(normalized, scores)

	emotion, score := topDeviceEmotion(scores)
	if score >= deviceEmotionClassificationMinScore {
		return emotion, "text_score"
	}
	return "说话", "default_speaking"
}

func applyDeviceEmotionHeuristics(text string, scores map[string]int) {
	if textContainsAny(text, "！", "!") {
		switch {
		case textContainsAny(text, "好", "棒", "成了", "可以", "漂亮", "恭喜", "稳", "赞"):
			scores["开心"] += 2
		case textContainsAny(text, "不行", "别", "住手", "过分", "离谱"):
			scores["生气"] += 2
		}
	}
	if textContainsAny(text, "？", "?") && textContainsAny(text, "怎么", "为什么", "哪", "谁", "啥", "吗", "呢", "是不是", "能不能") {
		scores["等待"] += 2
	}
	if strings.HasPrefix(text, "哈哈") || strings.HasPrefix(text, "嘿嘿") {
		scores["大笑"] += 2
	}
	if strings.HasPrefix(text, "唉") || strings.HasPrefix(text, "哎") {
		if textContainsAny(text, "抱歉", "可惜", "遗憾", "难", "糟") {
			scores["伤心"] += 2
		}
	}
	if textContainsAny(text, "哭笑不得", "又好气又好笑") {
		scores["大笑"] += 3
	}
}

func topDeviceEmotion(scores map[string]int) (string, int) {
	bestEmotion := ""
	bestScore := 0
	for _, emotion := range deviceEmotionPriority {
		score := scores[emotion]
		if score > bestScore {
			bestEmotion = emotion
			bestScore = score
		}
	}
	return bestEmotion, bestScore
}

func deviceEmotionFromExplicitMarker(text string) string {
	for _, match := range deviceEmotionMarkerPattern.FindAllStringSubmatch(text, -1) {
		if len(match) < 2 {
			continue
		}
		if emotion := normalizeDeviceEmotion(match[1]); emotion != "" {
			return emotion
		}
	}
	return ""
}

func deviceEmotionFromEmoji(text string) string {
	switch {
	case textContainsAny(text, "😂", "🤣", "😆", "😄", "😃", "😀", "😁", "😹"):
		return "大笑"
	case textContainsAny(text, "😊", "🙂", "😋", "🤗", "😌", "🥳", "👍", "👏", "✨", "🎉"):
		return "开心"
	case textContainsAny(text, "🥰", "😍", "😘", "😚", "😙", "😉", "🥺", "🥹", "😳", "💕", "💖", "❤️", "❤"):
		return "撒娇"
	case textContainsAny(text, "😢", "😭", "😞", "😔", "☹", "🙁", "😟", "🥲"):
		return "伤心"
	case textContainsAny(text, "😡", "😠", "🤬", "💢"):
		return "生气"
	case textContainsAny(text, "😴", "🥱", "💤"):
		return "休眠"
	case textContainsAny(text, "🤔", "🧐", "❓", "❔"):
		return "等待"
	case textContainsAny(text, "🗣", "💬"):
		return "说话"
	case textContainsAny(text, "👂", "🎧"):
		return "聆听"
	default:
		return ""
	}
}

func normalizeDeviceEmotion(value string) string {
	normalized := strings.ToLower(strings.Trim(value, " \t\r\n\"'“”‘’[]()（）{}【】<>《》:：=,，。.;；"))
	if normalized == "" {
		return ""
	}
	if emoji := deviceEmotionFromEmoji(normalized); emoji != "" {
		return emoji
	}
	switch {
	case textContainsAny(normalized, "大笑", "laugh", "lol", "joy", "excited"):
		return "大笑"
	case textContainsAny(normalized, "开心", "高兴", "happy", "smile", "smiling", "cheerful"):
		return "开心"
	case textContainsAny(normalized, "撒娇", "可爱", "害羞", "喜欢", "cute", "shy", "love", "lovely"):
		return "撒娇"
	case textContainsAny(normalized, "伤心", "难过", "sad", "cry", "crying", "upset"):
		return "伤心"
	case textContainsAny(normalized, "生气", "愤怒", "angry", "mad"):
		return "生气"
	case textContainsAny(normalized, "休眠", "困", "睡", "sleep", "sleepy", "tired"):
		return "休眠"
	case textContainsAny(normalized, "聆听", "听", "listen", "listening"):
		return "聆听"
	case textContainsAny(normalized, "说话", "讲话", "speak", "speaking", "talking"):
		return "说话"
	case textContainsAny(normalized, "等待", "思考", "wait", "waiting", "think", "thinking"):
		return "等待"
	case textContainsAny(normalized, "待机", "平静", "neutral", "idle", "calm"):
		return "待机"
	case textContainsAny(normalized, "充电", "charge", "charging", "battery"):
		return "充电"
	default:
		return ""
	}
}

func textContainsAny(text string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(text, candidate) {
			return true
		}
	}
	return false
}
