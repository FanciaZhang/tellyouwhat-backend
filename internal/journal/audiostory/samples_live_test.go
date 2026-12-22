package audiostory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/journal/provider"
)

// Fictional material only. Preserve the first take (including a failure) under
// a new, private evidence directory. This is separate from CI and the smoke test.
var listeningSet = []struct{ name, body string }{
	{"01-station", "坐到终点我才发现，伞还靠在出门那把椅子上。车门一开，站台上全是水。小郑已经撑着伞在那儿等了。他看了看我，又看了看伞，先把自己的半边收了收。我俩笑了一路。"},
	{"02-dinner", "楼下那家店终于开门了。我拿筷子一敲，糖壳就裂了，里面是热的。刚想再吃一口，手机震了两下。组里说故障已经恢复，今晚不用回公司了。老板问我加不加饭。我说加，两碗。"},
	{"03-trip", longDay},
	{"04-lamp", "夜里两点半，我把床边的台灯关了。还是睡不着。窗帘底下留了一小条光，刚好照到拖鞋。我盯着它发了会儿呆。也没想明白什么。"},
	{"05-home", "翻到旧菜谱，才发现那句少放一点盐是外婆的字。我一直以为是我自己写的。今天做的汤有点咸。想家了。"},
	{"06-sunday", "下午我什么也没做。趴在桌上，看日头一点一点从玻璃杯上挪走。手机没响。我喜欢这样。"},
	{"07-couple", "我和爱人出差两地，隔了好久才见面。门一关，我们先抱了一会儿。晚上亲热的时候我有点着急，她说自己其实并不舒服。我愣了一下，停了下来。我们聊到很晚，说好下次别着急。"},
	{"08-promise", "临睡前她又问我，还记不记得上次约好的暗号。我说当然记得，明明已经忘了。她揭穿我的时候，我俩把被子蒙到头顶，笑了半天。最后是她先睡着的。"},
	{"09-boundary", "今天和男朋友说起同居。他觉得省房租挺好的，我却还想一个人住。我很喜欢他，也想保留自己的空间。这两句话我都说了，没像上次那样只说前半句。"},
	{"10-meeting", "听证会上，有人提议把公园的开放时间推迟一小时。邻居说这样方便管理。我不赞成，五点下班的人能进去，五点上班的人呢？这只是我的看法，还没投票。"},
	{"11-irony", "公告上写着缩短等候时间。我在窗口等了九十分钟。真是够快的🙃。朋友以为我在夸他们。我说没有，我说的是反话。"},
	{"12-report", "小林转给我一张截图，说新规下周就要实施。街道的答复是还在征求意见。我没看到正式文件，所以不确定。至于要不要改，我倾向赞成，老赵反对。"},
}

const longDay = `今天总算去了一趟海边。上次说要去的时候还是四月，等到我们俩都找得出一个完整的周末，树叶已经开始往下掉了。
早上五点四十，我被自己的闹钟吓醒。枕头另一边空着，我以为小周已经出发了，结果她只是去厨房热了两个包子，端着盘子问我咸的甜的。我随手拿了一个，咬下去全是豆沙。
下楼的时候天还没亮，小区门口的早餐摊刚把遮雨棚支起来，旁边一辆小货车在卸牛奶。我俩走得太急，差点坐上反方向的公交。好在司机探出头来问了一句，去南站的吧？我说是。他说那你们得过马路。
到了车站，小周跟着指示牌一路往前走，我就跟在后面看手机。走到检票口，我才发现我们买的是明天的票。当时心里一下就凉了，我甚至想好了要怎么跟民宿老板解释。小周把我的手机拿过去看了看，告诉我那是回程。去程在上面一行。差点把我自己吓死。
火车上人不多。我们前面坐着个戴红帽子的小朋友，一路在数电线杆，数到三十七就乱了，乱了就重新数。后来我也跟着数了一会儿，发现这事还挺难的。进隧道的时候玻璃上突然出现两张脸，我才发现我跟小周笑得一模一样。
九点多到了县城。车站旁边有家卖面的小铺子，门口只摆了三张桌子。我要了一碗海鲜面，小周问能不能把虾换成鸡蛋。老板说可以，然后给她端来一碗面，碗里卧着足足四个荷包蛋。她分了我两个，我把虾都给了她。写到这儿我也想不明白，她当时到底为什么要换。
吃完面，沿着小路往海边走。地图上明明画着一条直线，走到头却是一堵墙。墙那边有人在晒渔网，隔着墙跟我们说得从学校后面绕过去。我们照着他说的走了二十分钟，总算看见了海。海面灰扑扑的，一点也不像照片里那么蓝。风吹得人眼睛都睁不开。
我带了相机，背了一路，想着到了海边怎么也得拍几张。拿出来才发现存储卡还插在家里那台电脑上。小周说那就用眼睛看吧。说完她自己掏出手机，一口气拍了四十多张。回头看她拍的照片，有一半都是我在低头找卡。
中午我们找了块背风的地方坐下，分了一袋橘子。橘子很酸，吃完牙根发软。我把橘子皮攒在一个空袋子里，准备等会儿带走。有只海鸥一直在附近转，我还以为它要抢吃的，它看了我们一眼就飞走了。
下午两点，工作群里有人问昨天那份表放在哪儿了。我翻了半天聊天记录，终于找到文件发过去。对方回了个收到。我松了口气，把手机调成静音。原本还担心要找地方打开电脑，好在最后没有。
我们去了旧码头边上一家书店。门上挂着一个小铜铃，一推门就响。店里很窄，两个人要侧着身子才能错开。我在最里面的架子上找到一本旧地图册，翻到这座县城，发现早上那堵墙的位置以前还真是条路。小周过来看了看，说那咱们也没走错，只是来晚了二十年。
天快黑的时候，风反倒小了。我们沿着堤坝往回走，远处几盏船灯慢慢亮起来。走到路口，我问她明天还想不想再来。她说想，但是不想早起。我说那就睡到自然醒。
晚上回到民宿，把鞋脱在门口，倒出来小半把沙子。洗完澡我坐在床沿，重新确认了一遍回程车票。确实是明天，下午四点二十。小周已经睡着了。我把闹钟关了。`

func TestLiveListeningSet(t *testing.T) {
	if os.Getenv("JOURNAL_LIVE_LISTENING_SET") != "1" {
		t.Skip("opt-in Journal-development listening run")
	}
	dir := os.Getenv("JOURNAL_AUDIO_STORY_EVIDENCE")
	if dir == "" {
		t.Fatal("private empty destination required")
	}
	writer := provider.New(provider.Config{BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKey: os.Getenv("JOURNAL_ARK_API_KEY"), ProModel: os.Getenv("JOURNAL_ARK_PRO_MODEL_ID")}, nil)
	audio, err := NewSeedAudio(os.Getenv("JOURNAL_AUDIO_STORY_API_KEY"), 1, budget(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Writer: writer, Audio: audio}
	for _, sc := range listeningSet {
		t.Run(sc.name, func(t *testing.T) {
			target := filepath.Join(dir, sc.name)
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			var phrases []string
			var paragraphs []provider.AudioParagraph
			for _, paragraph := range strings.Split(sc.body, "\n") {
				if paragraph == "" {
					continue
				}
				for len(paragraph) > 0 {
					edge := strings.IndexAny(paragraph, "，。？！；")
					n := len(paragraph)
					if edge >= 0 {
						_, size := utf8.DecodeRuneInString(paragraph[edge:])
						n = edge + size
					}
					phrases = append(phrases, paragraph[:n])
					paragraph = paragraph[n:]
				}
				paragraphs = append(paragraphs, provider.AudioParagraph{Through: len(phrases)})
			}
			start := time.Now()
			calls := 0
			check := func() error { calls++; return nil }
			if sc.name == "11-irony" {
				paragraphs[0].Mood = 2
			}
			in := Input{Stage: "script", Phrases: phrases, Paragraphs: paragraphs}
			d, err := e.Generate(context.Background(), in, check)
			if err != nil {
				t.Fatal(err)
			}
			review, _ := json.Marshal(map[string]any{"script": d.Script, "voices": Voices()})
			if os.WriteFile(filepath.Join(target, "review.json"), review, 0600) != nil {
				t.Fatal("write")
			}
			confirmed := confirm(*d.Script, phrases)
			request, _ := json.Marshal(confirmed)
			if os.WriteFile(filepath.Join(target, "confirmed.json"), request, 0600) != nil {
				t.Fatal("write")
			}
			result, err := e.Generate(context.Background(), confirmed, check)
			t.Logf("elapsed=%s renders=%d duration=%d phrases=%d cues=%d", time.Since(start).Round(time.Second), calls-2, result.DurationMS, len(phrases), len(result.Cues))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Cues) != len(phrases) {
				t.Fatal("coverage")
			}
			data, _ := json.Marshal(result)
			for name, b := range map[string][]byte{"result.json": data, "listen.mp3": result.Audio, "source.txt": []byte(sc.body)} {
				if os.WriteFile(filepath.Join(target, name), b, 0600) != nil {
					t.Fatal("write")
				}
			}
		})
	}
}
