package scene

// 「当前在谁的世界里」的解析。
//
// 采集物的「采到过」要按**世界**记,而不是按账号 —— 在别人世界里采的点若写进自己的记录,
// 自己世界里同 id 的刷新点会莫名变灰。世界的身份用房主 uin 表示:
// 自己世界 = 自己的 uin,别人世界 = 对方的 uin。
//
// 来源是 ZoneSceneApplyVisitResultNotify(0x02d9)的 owner_uin 字段。

import (
	"bytes"
	"strconv"

	"google.golang.org/protobuf/encoding/protowire"
)

// OpApplyVisitResultNotify 是 s2c 的「申请访问他人世界的结果」通知。
const OpApplyVisitResultNotify = 0x02d9

// ParseVisitOwner 从 0x02d9 里取房主身份。
//
// 结构(见游戏描述符):
//
//	ZoneSceneApplyVisitResultNotify {
//	    ret_info(1)     RetInfo
//	    owner_name(2)   string
//	    agree(3)        bool
//	    owner_uin(4)    uint64
//	}
//
// 返回 owner(优先 uin 的十进制串;uin 缺失时退回 owner_name)。
// agree=false(对方拒绝)时 owner 为空 —— 那种情况并没有真的进去。
func ParseVisitOwner(appBody []byte) (owner string, ok bool) {
	body := appBody
	if i := bytes.Index(body, tsf4gMark); i >= 0 {
		body = body[:i]
	}
	var name string
	var uin uint64
	agree := true
	hasAgree := false
	scanFields(body, func(num protowire.Number, typ protowire.Type, raw []byte, v uint64) {
		switch num {
		case 2:
			if typ == protowire.BytesType {
				name = string(raw)
			}
		case 3:
			if typ == protowire.VarintType {
				agree, hasAgree = v != 0, true
			}
		case 4:
			if typ == protowire.VarintType {
				uin = v
			}
		}
	})
	if hasAgree && !agree {
		return "", false // 被拒绝,并没有进到别人世界
	}
	if uin != 0 {
		return strconv.FormatUint(uin, 10), true
	}
	if name != "" {
		return name, true
	}
	return "", false
}
