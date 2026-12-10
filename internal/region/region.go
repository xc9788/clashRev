// Package region infers a node's country/region from its display name. Clash
// providers conventionally encode the location in the node name using flags,
// ISO codes, Chinese names or city names. Name-based inference works offline
// and does not leak subscription contents to a third-party GeoIP service.
package region

import (
	"strings"

	"clashrev/internal/model"
)

type definition struct {
	code    string
	name    string
	flag    string
	rank    int
	aliases []string
}

var unknown = model.Country{Code: "XX", Name: "其他", Flag: "🌐", Rank: 900}

// Definitions are ordered deliberately: more specific names come before
// ambiguous short names (for example 印度尼西亚 before 印度, 白俄罗斯 before
// 俄罗斯) and Greater China regions before 中国.
var definitions = []definition{
	{code: "HK", name: "香港", flag: "🇭🇰", rank: 10, aliases: []string{"香港", "深港", "广港", "沪港", "港", "HONG KONG", "HONGKONG", "HKG", "HK", "KOWLOON"}},
	{code: "TW", name: "台湾", flag: "🇹🇼", rank: 20, aliases: []string{"台湾", "台灣", "台北", "新北", "桃园", "桃園", "台中", "台南", "高雄", "彰化", "新竹", "台", "TAIWAN", "TAIPEI", "TAI WAN", "TWN", "TW"}},
	{code: "MO", name: "澳门", flag: "🇲🇴", rank: 30, aliases: []string{"澳门", "澳門", "MACAU", "MACAO", "MO"}},
	{code: "JP", name: "日本", flag: "🇯🇵", rank: 40, aliases: []string{"日本", "东京", "東京", "大阪", "埼玉", "川日", "沪日", "滬日", "深日", "广日", "廣日", "JAPAN", "TOKYO", "OSAKA", "SAITAMA", "JP", "JPN"}},
	{code: "SG", name: "新加坡", flag: "🇸🇬", rank: 50, aliases: []string{"新加坡", "狮城", "獅城", "坡", "SINGAPORE", "SG", "SGP"}},
	{code: "US", name: "美国", flag: "🇺🇸", rank: 60, aliases: []string{"美国", "美國", "洛杉矶", "洛杉磯", "圣何塞", "聖何塞", "硅谷", "西雅图", "西雅圖", "纽约", "紐約", "波特兰", "波特蘭", "达拉斯", "達拉斯", "凤凰城", "鳳凰城", "费利蒙", "拉斯维加斯", "芝加哥", "圣克拉拉", "阿什本", "迈阿密", "美", "UNITED STATES", "LOS ANGELES", "SAN JOSE", "SEATTLE", "NEW YORK", "DALLAS", "PHOENIX", "CHICAGO", "SILICON VALLEY", "USA", "US"}},
	{code: "KR", name: "韩国", flag: "🇰🇷", rank: 70, aliases: []string{"韩国", "韓國", "南韩", "南韓", "首尔", "首爾", "春川", "KOREA", "SEOUL", "CHUNCHEON", "KR", "KOR"}},
	{code: "GB", name: "英国", flag: "🇬🇧", rank: 80, aliases: []string{"英国", "英國", "伦敦", "倫敦", "UNITED KINGDOM", "LONDON", "UK", "GBR", "GB"}},
	{code: "DE", name: "德国", flag: "🇩🇪", rank: 90, aliases: []string{"德国", "德國", "法兰克福", "法蘭克福", "GERMANY", "FRANKFURT", "DE", "DEU"}},
	{code: "FR", name: "法国", flag: "🇫🇷", rank: 100, aliases: []string{"法国", "法國", "巴黎", "FRANCE", "PARIS", "FR"}},
	{code: "CA", name: "加拿大", flag: "🇨🇦", rank: 110, aliases: []string{"加拿大", "多伦多", "多倫多", "温哥华", "溫哥華", "蒙特利尔", "CANADA", "TORONTO", "VANCOUVER", "MONTREAL", "CA"}},
	{code: "AU", name: "澳大利亚", flag: "🇦🇺", rank: 120, aliases: []string{"澳大利亚", "澳大利亞", "澳洲", "悉尼", "墨尔本", "AUSTRALIA", "SYDNEY", "MELBOURNE", "AU"}},
	{code: "NL", name: "荷兰", flag: "🇳🇱", rank: 130, aliases: []string{"荷兰", "荷蘭", "阿姆斯特丹", "NETHERLANDS", "AMSTERDAM", "NL"}},
	{code: "BY", name: "白俄罗斯", flag: "🇧🇾", rank: 140, aliases: []string{"白俄罗斯", "白俄羅斯", "BELARUS", "BY"}},
	{code: "RU", name: "俄罗斯", flag: "🇷🇺", rank: 150, aliases: []string{"俄罗斯", "俄羅斯", "莫斯科", "RUSSIA", "MOSCOW", "RU"}},
	{code: "TR", name: "土耳其", flag: "🇹🇷", rank: 160, aliases: []string{"土耳其", "伊斯坦布尔", "伊斯坦堡", "TURKEY", "ISTANBUL", "TR"}},
	{code: "ID", name: "印度尼西亚", flag: "🇮🇩", rank: 170, aliases: []string{"印度尼西亚", "印度尼西亞", "印尼", "雅加达", "雅加達", "INDONESIA", "JAKARTA", "ID"}},
	{code: "IN", name: "印度", flag: "🇮🇳", rank: 180, aliases: []string{"印度", "孟买", "孟買", "INDIA", "MUMBAI", "IN"}},
	{code: "MY", name: "马来西亚", flag: "🇲🇾", rank: 190, aliases: []string{"马来西亚", "馬來西亞", "吉隆坡", "MALAYSIA", "KUALA LUMPUR", "MY"}},
	{code: "TH", name: "泰国", flag: "🇹🇭", rank: 200, aliases: []string{"泰国", "泰國", "曼谷", "THAILAND", "BANGKOK", "TH"}},
	{code: "PH", name: "菲律宾", flag: "🇵🇭", rank: 210, aliases: []string{"菲律宾", "菲律賓", "马尼拉", "馬尼拉", "PHILIPPINES", "MANILA", "PH"}},
	{code: "VN", name: "越南", flag: "🇻🇳", rank: 220, aliases: []string{"越南", "胡志明", "河内", "河內", "VIETNAM", "VIET NAM", "VN"}},
	{code: "AE", name: "阿联酋", flag: "🇦🇪", rank: 230, aliases: []string{"阿联酋", "阿聯酋", "迪拜", "杜拜", "UNITED ARAB EMIRATES", "DUBAI", "UAE", "AE"}},
	{code: "CN", name: "中国", flag: "🇨🇳", rank: 240, aliases: []string{"中国", "中國", "回国", "回國", "中国大陆", "中國大陸", "北京", "上海", "广州", "廣州", "深圳", "杭州", "成都", "CHINA", "MAINLAND", "CN"}},
	{code: "CH", name: "瑞士", flag: "🇨🇭", rank: 250, aliases: []string{"瑞士", "苏黎世", "蘇黎世", "SWITZERLAND", "ZURICH", "CH"}},
	{code: "SE", name: "瑞典", flag: "🇸🇪", rank: 260, aliases: []string{"瑞典", "斯德哥尔摩", "SWEDEN", "STOCKHOLM", "SE"}},
	{code: "NO", name: "挪威", flag: "🇳🇴", rank: 270, aliases: []string{"挪威", "奥斯陆", "NORWAY", "OSLO", "NO"}},
	{code: "FI", name: "芬兰", flag: "🇫🇮", rank: 280, aliases: []string{"芬兰", "芬蘭", "赫尔辛基", "FINLAND", "HELSINKI", "FI"}},
	{code: "DK", name: "丹麦", flag: "🇩🇰", rank: 290, aliases: []string{"丹麦", "丹麥", "哥本哈根", "DENMARK", "COPENHAGEN", "DK"}},
	{code: "PL", name: "波兰", flag: "🇵🇱", rank: 300, aliases: []string{"波兰", "波蘭", "华沙", "POLAND", "WARSAW", "PL"}},
	{code: "ES", name: "西班牙", flag: "🇪🇸", rank: 310, aliases: []string{"西班牙", "马德里", "SPAIN", "MADRID", "ES"}},
	{code: "IT", name: "意大利", flag: "🇮🇹", rank: 320, aliases: []string{"意大利", "米兰", "米蘭", "罗马", "羅馬", "ITALY", "MILAN", "ROME", "IT"}},
	{code: "IE", name: "爱尔兰", flag: "🇮🇪", rank: 330, aliases: []string{"爱尔兰", "愛爾蘭", "都柏林", "IRELAND", "DUBLIN", "IE"}},
	{code: "BE", name: "比利时", flag: "🇧🇪", rank: 340, aliases: []string{"比利时", "比利時", "布鲁塞尔", "BELGIUM", "BRUSSELS", "BE"}},
	{code: "AT", name: "奥地利", flag: "🇦🇹", rank: 350, aliases: []string{"奥地利", "奧地利", "维也纳", "AUSTRIA", "VIENNA", "AT"}},
	{code: "CZ", name: "捷克", flag: "🇨🇿", rank: 360, aliases: []string{"捷克", "布拉格", "CZECH", "PRAGUE", "CZ"}},
	{code: "HU", name: "匈牙利", flag: "🇭🇺", rank: 370, aliases: []string{"匈牙利", "布达佩斯", "HUNGARY", "BUDAPEST", "HU"}},
	{code: "RO", name: "罗马尼亚", flag: "🇷🇴", rank: 380, aliases: []string{"罗马尼亚", "羅馬尼亞", "ROMANIA", "RO"}},
	{code: "UA", name: "乌克兰", flag: "🇺🇦", rank: 390, aliases: []string{"乌克兰", "烏克蘭", "基辅", "基輔", "UKRAINE", "KYIV", "UA"}},
	{code: "IL", name: "以色列", flag: "🇮🇱", rank: 400, aliases: []string{"以色列", "特拉维夫", "ISRAEL", "TEL AVIV", "IL"}},
	{code: "SA", name: "沙特阿拉伯", flag: "🇸🇦", rank: 410, aliases: []string{"沙特", "沙特阿拉伯", "利雅得", "SAUDI", "RIYADH", "SA"}},
	{code: "ZA", name: "南非", flag: "🇿🇦", rank: 420, aliases: []string{"南非", "约翰内斯堡", "SOUTH AFRICA", "JOHANNESBURG", "ZA"}},
	{code: "BR", name: "巴西", flag: "🇧🇷", rank: 430, aliases: []string{"巴西", "圣保罗", "聖保羅", "BRAZIL", "SAO PAULO", "BR"}},
	{code: "MX", name: "墨西哥", flag: "🇲🇽", rank: 440, aliases: []string{"墨西哥", "MEXICO", "MX"}},
	{code: "AR", name: "阿根廷", flag: "🇦🇷", rank: 450, aliases: []string{"阿根廷", "ARGENTINA", "AR"}},
	{code: "CL", name: "智利", flag: "🇨🇱", rank: 460, aliases: []string{"智利", "CHILE", "CL"}},
	{code: "NZ", name: "新西兰", flag: "🇳🇿", rank: 470, aliases: []string{"新西兰", "紐西蘭", "奥克兰", "奧克蘭", "NEW ZEALAND", "AUCKLAND", "NZ"}},
	{code: "PT", name: "葡萄牙", flag: "🇵🇹", rank: 480, aliases: []string{"葡萄牙", "里斯本", "PORTUGAL", "LISBON", "PT"}},
	{code: "GR", name: "希腊", flag: "🇬🇷", rank: 490, aliases: []string{"希腊", "希臘", "雅典", "GREECE", "ATHENS", "GR"}},
	{code: "EG", name: "埃及", flag: "🇪🇬", rank: 500, aliases: []string{"埃及", "开罗", "EGYPT", "CAIRO", "EG"}},
	{code: "PK", name: "巴基斯坦", flag: "🇵🇰", rank: 510, aliases: []string{"巴基斯坦", "PAKISTAN", "PK"}},
	{code: "BD", name: "孟加拉", flag: "🇧🇩", rank: 520, aliases: []string{"孟加拉", "BANGLADESH", "BD"}},
	{code: "KH", name: "柬埔寨", flag: "🇰🇭", rank: 530, aliases: []string{"柬埔寨", "金边", "金邊", "CAMBODIA", "PHNOM PENH", "KH"}},
	{code: "MM", name: "缅甸", flag: "🇲🇲", rank: 540, aliases: []string{"缅甸", "緬甸", "MYANMAR", "MM"}},
	{code: "MN", name: "蒙古", flag: "🇲🇳", rank: 550, aliases: []string{"蒙古", "MONGOLIA", "MN"}},
	{code: "NP", name: "尼泊尔", flag: "🇳🇵", rank: 560, aliases: []string{"尼泊尔", "尼泊爾", "NEPAL", "NP"}},
	{code: "LK", name: "斯里兰卡", flag: "🇱🇰", rank: 570, aliases: []string{"斯里兰卡", "SRI LANKA", "LK"}},
	{code: "KZ", name: "哈萨克斯坦", flag: "🇰🇿", rank: 580, aliases: []string{"哈萨克", "哈薩克", "KAZAKHSTAN", "KZ"}},
	{code: "IR", name: "伊朗", flag: "🇮🇷", rank: 590, aliases: []string{"伊朗", "IRAN", "IR"}},
	{code: "IQ", name: "伊拉克", flag: "🇮🇶", rank: 600, aliases: []string{"伊拉克", "IRAQ", "IQ"}},
	{code: "QA", name: "卡塔尔", flag: "🇶🇦", rank: 610, aliases: []string{"卡塔尔", "卡塔爾", "QATAR", "QA"}},
	{code: "KW", name: "科威特", flag: "🇰🇼", rank: 620, aliases: []string{"科威特", "KUWAIT", "KW"}},
	{code: "OM", name: "阿曼", flag: "🇴🇲", rank: 630, aliases: []string{"阿曼", "OMAN", "OM"}},
	{code: "JO", name: "约旦", flag: "🇯🇴", rank: 640, aliases: []string{"约旦", "約旦", "JORDAN", "JO"}},
	{code: "LB", name: "黎巴嫩", flag: "🇱🇧", rank: 650, aliases: []string{"黎巴嫩", "LEBANON", "LB"}},
	{code: "CY", name: "塞浦路斯", flag: "🇨🇾", rank: 660, aliases: []string{"塞浦路斯", "CYPRUS", "CY"}},
	{code: "MT", name: "马耳他", flag: "🇲🇹", rank: 670, aliases: []string{"马耳他", "馬耳他", "MALTA", "MT"}},
	{code: "IS", name: "冰岛", flag: "🇮🇸", rank: 680, aliases: []string{"冰岛", "冰島", "ICELAND", "IS"}},
	{code: "EE", name: "爱沙尼亚", flag: "🇪🇪", rank: 690, aliases: []string{"爱沙尼亚", "愛沙尼亞", "ESTONIA", "EE"}},
	{code: "LV", name: "拉脱维亚", flag: "🇱🇻", rank: 700, aliases: []string{"拉脱维亚", "拉脫維亞", "LATVIA", "LV"}},
	{code: "LT", name: "立陶宛", flag: "🇱🇹", rank: 710, aliases: []string{"立陶宛", "LITHUANIA", "LT"}},
	{code: "SK", name: "斯洛伐克", flag: "🇸🇰", rank: 720, aliases: []string{"斯洛伐克", "SLOVAKIA", "SK"}},
	{code: "SI", name: "斯洛文尼亚", flag: "🇸🇮", rank: 730, aliases: []string{"斯洛文尼亚", "斯洛文尼亞", "SLOVENIA", "SI"}},
	{code: "HR", name: "克罗地亚", flag: "🇭🇷", rank: 740, aliases: []string{"克罗地亚", "克羅地亞", "CROATIA", "HR"}},
	{code: "RS", name: "塞尔维亚", flag: "🇷🇸", rank: 750, aliases: []string{"塞尔维亚", "塞爾維亞", "SERBIA", "RS"}},
	{code: "BG", name: "保加利亚", flag: "🇧🇬", rank: 760, aliases: []string{"保加利亚", "保加利亞", "BULGARIA", "BG"}},
	{code: "GE", name: "格鲁吉亚", flag: "🇬🇪", rank: 770, aliases: []string{"格鲁吉亚", "格魯吉亞", "GEORGIA", "GE"}},
	{code: "AM", name: "亚美尼亚", flag: "🇦🇲", rank: 780, aliases: []string{"亚美尼亚", "亞美尼亞", "ARMENIA", "AM"}},
	{code: "AZ", name: "阿塞拜疆", flag: "🇦🇿", rank: 790, aliases: []string{"阿塞拜疆", "AZERBAIJAN", "AZ"}},
	{code: "MD", name: "摩尔多瓦", flag: "🇲🇩", rank: 800, aliases: []string{"摩尔多瓦", "摩爾多瓦", "MOLDOVA", "MD"}},
	{code: "CO", name: "哥伦比亚", flag: "🇨🇴", rank: 810, aliases: []string{"哥伦比亚", "哥倫比亞", "COLOMBIA", "CO"}},
	{code: "PE", name: "秘鲁", flag: "🇵🇪", rank: 820, aliases: []string{"秘鲁", "秘魯", "PERU", "PE"}},
	{code: "VE", name: "委内瑞拉", flag: "🇻🇪", rank: 830, aliases: []string{"委内瑞拉", "VENEZUELA", "VE"}},
	{code: "EC", name: "厄瓜多尔", flag: "🇪🇨", rank: 840, aliases: []string{"厄瓜多尔", "ECUADOR", "EC"}},
	{code: "UY", name: "乌拉圭", flag: "🇺🇾", rank: 850, aliases: []string{"乌拉圭", "URUGUAY", "UY"}},
	{code: "PY", name: "巴拉圭", flag: "🇵🇾", rank: 860, aliases: []string{"巴拉圭", "PARAGUAY", "PY"}},
	{code: "BO", name: "玻利维亚", flag: "🇧🇴", rank: 870, aliases: []string{"玻利维亚", "玻利維亞", "BOLIVIA", "BO"}},
	{code: "CR", name: "哥斯达黎加", flag: "🇨🇷", rank: 880, aliases: []string{"哥斯达黎加", "COSTA RICA", "CR"}},
	{code: "PA", name: "巴拿马", flag: "🇵🇦", rank: 890, aliases: []string{"巴拿马", "巴拿馬", "PANAMA", "PA"}},
	{code: "PR", name: "波多黎各", flag: "🇵🇷", rank: 900, aliases: []string{"波多黎各", "PUERTO RICO", "PR"}},
}

var byCode map[string]model.Country
var byCodeAliases map[string][]string

func init() {
	byCode = make(map[string]model.Country, len(definitions)+1)
	byCodeAliases = make(map[string][]string, len(definitions))
	byCode["XX"] = unknown
	for _, d := range definitions {
		byCode[d.code] = model.Country{Code: d.code, Name: d.name, Flag: d.flag, Rank: d.rank}
		byCodeAliases[d.code] = d.aliases
	}
}

// Infer returns the detected country. It never returns an error; unmatched
// names fall into the "其他" bucket.
func Infer(name string) model.Country {
	if code := flagCountry(name); code != "" {
		if country, ok := byCode[code]; ok {
			return country
		}
	}
	upper := strings.ToUpper(strings.TrimSpace(name))
	for _, d := range definitions {
		for _, alias := range d.aliases {
			if containsAlias(upper, alias) {
				return byCode[d.code]
			}
		}
	}
	return unknown
}

// ByCode returns a country by ISO code, or the unknown country.
func ByCode(code string) model.Country {
	if country, ok := byCode[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return country
	}
	return unknown
}

// AllCountries exposes the country table in display order.
func AllCountries() []model.Country {
	out := make([]model.Country, 0, len(definitions))
	for _, d := range definitions {
		out = append(out, byCode[d.code])
	}
	return out
}

func containsAlias(upper, alias string) bool {
	if alias == "" {
		return false
	}
	if isASCII(alias) {
		needle := strings.ToUpper(alias)
		offset := 0
		for {
			idx := strings.Index(upper[offset:], needle)
			if idx < 0 {
				return false
			}
			start := offset + idx
			end := start + len(needle)
			if (start == 0 || !isASCIIWord(upper[start-1])) && (end == len(upper) || !isASCIIWord(upper[end])) {
				return true
			}
			offset = start + 1
			if offset >= len(upper) {
				return false
			}
		}
	}
	return strings.Contains(upper, alias)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIWord(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

func flagCountry(name string) string {
	runes := []rune(name)
	for i := 0; i+1 < len(runes); i++ {
		a, b := runes[i], runes[i+1]
		if a >= 0x1F1E6 && a <= 0x1F1FF && b >= 0x1F1E6 && b <= 0x1F1FF {
			code := string([]rune{'A' + (a - 0x1F1E6), 'A' + (b - 0x1F1E6)})
			if _, ok := byCode[code]; ok {
				return code
			}
		}
	}
	return ""
}
