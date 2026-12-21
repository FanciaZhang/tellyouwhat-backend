package readaloud

import (
	"context"
	"errors"
	"strings"
)

var ErrDiscovery = errors.New("voice inventory unavailable")

type DiscoveryIssue struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type DiscoveredVoices struct {
	Voices        []VoiceConfiguration `json:"voices"`
	Issues        []DiscoveryIssue     `json:"issues"`
	ProviderCount int                  `json:"providerCount"`
	SuggestedIDs  []string             `json:"suggestedIDs"`
}

// The V3 public list has repeated entries across categories. Keep one stable
// ID per voice in listening order. No runtime HTML scraping or account keys.
// Source: https://docs.volcengine.com/docs/doubao-voice/voice-list-3-0-1?lang=zh
type publicVoice struct {
	id, name, category, languages string
}

// https://docs.volcengine.com/docs/doubao-voice/tone-list-3?lang=zh
// Only reviewed V2 additions belong here. Do not import the whole vendor
// inventory or activate a new voice when reading an existing publication.
const xiongerID = "zh_male_xionger_uranus_bigtts"

var publicVoices = []publicVoice{
	{"multi_female_zhixingnv_v3_uranus_bigtts", "知性女声 3.0", "通用场景", "zh-cn ja ko fr de it vi th id ms fil"},
	{"multi_male_m191_v3_uranus_bigtts", "云舟 3.0", "通用场景", "zh-cn ja ko es-es es-mx pt pt-br ru ar pl tr"},
	{"multi_female_tuanzi_v3_uranus_bigtts", "团子 3.0", "通用场景", "zh-cn"},
	{"multi_female_xiaohe_taiwan_v3_uranus_bigtts", "小何 3.0", "陪聊", "zh-cn"},
	{"multi_female_wenrouxiaoya_v3_uranus_bigtts", "温柔小雅 3.0", "通用场景", "zh-cn ja ko fr it es-es pt-br"},
	{"multi_male_shenyeboke_v3_uranus_bigtts", "深夜播客 3.0", "有声阅读", "zh-cn"},
	{"multi_male_youyoujunzi_v3_uranus_bigtts", "悠悠君子 3.0", "通用场景", "zh-cn"},
	{"multi_male_taocheng_v3_uranus_bigtts", "小天 3.0", "通用场景", "zh-cn ja ko de ru vi id"},
	{"multi_female_kefunvsheng_v3_uranus_bigtts", "暖阳女声 3.0", "客服场景", "zh-cn"},
	{"multi_female_wenroushunv_v3_uranus_bigtts", "温柔淑女 3.0", "通用场景", "zh-cn"},
	{"multi_male_ruyayichen_v3_uranus_bigtts", "儒雅逸辰 3.0", "视频配音", "zh-cn"},
	{"multi_male_qingcang_v3_uranus_bigtts", "擎苍 3.0", "有声阅读", "zh-cn"},
	{"multi_male_yangguangqingnian_v3_uranus_bigtts", "阳光青年 3.0", "通用场景", "zh-cn"},
	{"multi_female_liuchangnv_v3_uranus_bigtts", "流畅女声 3.0", "视频配音", "zh-cn"},
	{"multi_female_xinlingjitang_v3_uranus_bigtts", "心灵鸡汤 3.0", "通用场景", "zh-cn"},
	{"multi_female_yingyujiaoxue_v3_uranus_bigtts", "Tina老师 3.0", "教学场景", "zh-cn"},
	{"multi_female_sichuandialectfemalevoicedb_3_v3_uranus_bigtts", "安逸川妹 3.0", "趣味口音", "zh-cn"},
	{"multi_female_cantonesefemalevoicedb_4_v3_uranus_bigtts", "粤语小洁 3.0", "趣味口音", "zh-cn"},
	{"multi_male_cantonesemalevoicedb_3_v3_uranus_bigtts", "粤语小滨 3.0", "趣味口音", "zh-cn"},
	{"multi_female_changshadialectfemalevoicedb_1_v3_uranus_bigtts", "长沙小湘 3.0", "趣味口音", "zh-cn"},
	{"multi_female_henandialectfemalevoicedb_1_v3_uranus_bigtts", "豫州小妮 3.0", "趣味口音", "zh-cn"},
	{"multi_female_huoliyingxiao_nv_v3_uranus_bigtts", "活力小满 3.0", "客服场景", "zh-cn"},
	{"multi_male_kailangdidi_v3_uranus_bigtts", "开朗弟弟 3.0", "陪聊", "zh-cn"},
	{"multi_male_xuanyijieshuo_v3_uranus_bigtts", "悬疑解说 3.0", "有声阅读", "zh-cn"},
	{"multi_female_tvbnv_v3_uranus_bigtts", "TVB女声 3.0", "视频配音", "zh-cn"},
	{"multi_male_yizhipiannan_v3_uranus_bigtts", "译制片男 3.0", "视频配音", "zh-cn"},
	{"multi_female_chunribu_v3_uranus_bigtts", "春日部姐姐 3.0", "陪聊", "zh-cn"},
	{"multi_female_qiaopinv_v3_uranus_bigtts", "俏皮女声 3.0", "视频配音", "zh-cn"},
	{"multi_female_shaoergushi_v3_uranus_bigtts", "少儿故事 3.0", "有声阅读", "zh-cn"},
	{"multi_female_xiaoxue_v3_uranus_bigtts", "儿童绘本 3.0", "有声阅读", "zh-cn"},
	{"multi_female_wenroucuishou_lingling_v3_uranus_bigtts", "外呼凌凌 3.0", "客服场景", "zh-cn"},
	{"multi_female_jietingkefu_wanjun_v3_uranus_bigtts", "客服婉君 3.0", "客服场景", "zh-cn"},
	{"multi_female_yingxiaokefu_xiaonan_v3_uranus_bigtts", "营销小楠 3.0", "客服场景", "zh-cn"},
	{"multi_female_mizai_v3_uranus_bigtts", "黑猫侦探社咪仔 3.0", "视频配音", "zh-cn"},
	{"multi_male_lanyinmianbao_v3_uranus_bigtts", "懒音绵宝 3.0", "视频配音", "zh-cn"},
	{"multi_male_liangsangmengzai_v3_uranus_bigtts", "亮嗓萌仔 3.0", "视频配音", "zh-cn"},
	{"multi_female_peiqi_v3_uranus_bigtts", "佩奇猪 3.0", "视频配音", "zh-cn"},
	{"multi_male_sunwukong_v3_uranus_bigtts", "猴哥 3.0", "视频配音", "zh-cn"},
	{"multi_male_jamie_v3_uranus_bigtts", "Jamie 3.0", "通用场景", "en fr de es-es es-mx nl sv no da fi uk"},
	{"multi_female_stokie_v3_uranus_bigtts", "Stokie 3.0", "陪聊", "en-gb"},
	{"multi_male_audiobooknick_v3_uranus_bigtts", "Peter 3.0", "有声阅读", "en"},
	{"multi_female_dacey_v3_uranus_bigtts", "Dacey 3.0", "陪聊", "en fr es-es it nl vi th ms fil hi"},
	{"multi_male_michael_v3_uranus_bigtts", "Hank 3.0", "教学场景", "en"},
	{"multi_female_scarlet_p1_v3_uranus_bigtts", "Scarlet 3.0", "客服场景", "en"},
	{"multi_male_tim_v3_uranus_bigtts", "Tim 3.0", "陪聊", "en"},
	{"multi_female_lisaamused_v3_uranus_bigtts", "Grace 3.0", "陪聊", "en"},
	{"multi_male_emompho_v3_uranus_bigtts", "Mpho 3.0", "陪聊", "en"},
	{"multi_male_benukaudiobook_v3_uranus_bigtts", "Tobias 3.0", "有声阅读", "en-gb"},
	{"multi_female_mel_v3_uranus_bigtts", "Mel 3.0", "教学场景", "en"},
	{"multi_female_lisa_v3_uranus_bigtts", "Lisa 3.0", "陪聊", "en"},
	{"multi_female_myra_v3_uranus_bigtts", "Myra 3.0", "教学场景", "en"},
	{"multi_male_marcus_v3_uranus_bigtts", "Marcus 3.0", "有声阅读", "en"},
	{"multi_female_wenrouzhishijieshuonv_v3_uranus_bigtts", "Megan 3.0", "客服场景", "en"},
	{"multi_female_jenny_v3_uranus_bigtts", "Jenny 3.0", "客服场景", "en"},
	{"multi_male_m208_v3_uranus_bigtts", "Levi 3.0", "有声阅读", "en ar tr pl cs hu el ro hi pt pt-br"},
	{"multi_male_kevin_v3_uranus_bigtts", "Kevin 3.0", "教学场景", "en"},
	{"multi_female_myra_cmb_v3_uranus_bigtts", "Sunny 3.0", "教学场景", "en"},
	{"multi_female_emosarah_v3_uranus_bigtts", "Naomi 3.0", "陪聊", "en"},
	{"multi_female_sarah_v3_uranus_bigtts", "Sarah 3.0", "客服场景", "en"},
	{"multi_male_michael_kevin_v3_uranus_bigtts", "Michael_Kevin 3.0", "教学场景", "en"},
	{"multi_male_mpho_v3_uranus_bigtts", "Owen 3.0", "有声阅读", "en"},
	{"multi_female_lana_del_rey_parky_s_p1_v3_uranus_bigtts", "Ivy 3.0", "客服场景", "en"},
	{"multi_female_zendaya_p1_v3_uranus_bigtts", "Zendaya 3.0", "教学场景", "en"},
	{"multi_male_josh_coery_v3_uranus_bigtts", "Josiah 3.0", "教学场景", "en"},
	{"multi_female_sharron_v3_uranus_bigtts", "Sharron 3.0", "趣味口音", "en"},
	{"multi_female_rachel_p1_v3_uranus_bigtts", "Rachel 3.0", "趣味口音", "en"},
	{"multi_male_motivational-coach_v3_uranus_bigtts", "Rory 3.0", "趣味口音", "en"},
	{"multi_male_joker_v3_uranus_bigtts", "Joker 3.0", "趣味口音", "en"},
	{"multi_male_michael-mouse_v3_uranus_bigtts", "Chip 3.0", "趣味口音", "en"},
	{xiongerID, "熊二 2.0", "角色扮演", "zh-cn"},
}

// All voices within a language read the same public excerpt. Cloud previews
// never use any part of a user's entry. Admission and publication remain
// separate from listing public metadata.
const diaryPreview = "回家的路上，雨停了。走到桥边时，我忽然想起，今天还没有好好看过天空。"
const englishPreview = "On the way home, the rain stopped. At the bridge, I looked up at the sky for the first time that day."

type Discovery struct{}

func (Discovery) Candidates(ctx context.Context) (DiscoveredVoices, error) {
	if err := ctx.Err(); err != nil {
		return DiscoveredVoices{}, err
	}
	result := DiscoveredVoices{SuggestedIDs: []string{xiongerID}, ProviderCount: len(publicVoices), Voices: make([]VoiceConfiguration, 0, len(publicVoices)), Issues: []DiscoveryIssue{}}
	seen := map[string]bool{}
	for i, v := range publicVoices {
		voice := VoiceConfiguration{ID: v.id, Name: v.name, Description: v.category, Languages: strings.Fields(v.languages), Rank: i + 1,
			BillingClass: "unreviewed", Styles: []string{"natural", "calm", "storytelling"}, SupportsPitch: true, Dialects: []string{}, ProbeText: diaryPreview}
		if strings.HasPrefix(v.languages, "en") {
			voice.ProbeText = englishPreview
		} else if v.category == "通用场景" || v.category == "有声阅读" {
			voice.Dialects = []string{"beijing", "dongbei", "henan", "shaanxi", "shanghai", "sichuan", "tianjin", "yue"}
		}
		if seen[v.id] || voice.Voice().Validate() != nil {
			return DiscoveredVoices{}, ErrDiscovery
		}
		seen[v.id] = true
		result.Voices = append(result.Voices, voice)
	}
	return result, nil
}
