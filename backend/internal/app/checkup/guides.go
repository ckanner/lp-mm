package checkup

func guides() []Guide {
	inspect := Step{"checkup", "重新体检，逐项核对红项"}
	activate := Step{"settings", "完成开通核对后再启用"}
	return []Guide{
		{"VENUE", "新增场所", []Step{{"dictionaries", "登记场所和币种"}, {"externals", "登记接单户并核对账本绑定"}, {"settings", "核对场所规格、交易时段和费率"}, {"pairs", "匹配币对和对冲腿"}, inspect, activate}},
		{"BANK", "新增银行账户", []Step{{"dictionaries", "登记银行通道和法币"}, {"externals", "登记银行账户"}, {"accounts", "核对收付款账本和币种"}, {"recipients", "核对自有转出目标"}, inspect, activate}},
		{"FIAT", "新开法币", []Step{{"dictionaries", "启用法币编码"}, {"externals", "登记同币种收付款银行户"}, {"pairs", "配置币对和兑换腿"}, {"prices", "设置点差"}, {"parties", "核对客户限额"}, {"risk", "配置外汇持仓带和上限"}, inspect, {"settings", "完成 PAIR-07 核对后再启用法币"}}},
		{"PAIR", "新增币对", []Step{{"dictionaries", "核对币种和场所"}, {"externals", "确认对应的场所和银行账户"}, {"pairs", "定义币对、定价腿和执行腿"}, {"prices", "配置有效点差和档位"}, {"risk", "配置双向持仓带及上限"}, inspect, activate}},
		{"CUSTOMER", "新增客户", []Step{{"dictionaries", "核对法人和币种"}, {"externals", "核对收付款通道及账户"}, {"parties", "开通客户并配置限额"}, {"accounts", "核对往来和待分配账本"}, {"recipients", "登记客户收款白名单"}, {"prices", "核对客户币对及点差"}, inspect, activate}},
	}
}
