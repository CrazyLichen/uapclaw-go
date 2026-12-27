package routing

import "testing"

// TestForwardTables_SymphonyControlPlane 16.11a 控制面方法必须两张表都登记。
func TestForwardTables_SymphonyControlPlane(t *testing.T) {
	methods := []string{
		"skills.graph.build",
		"skills.graph.status",
		"skills.graph.get",
		"skills.graph.cancel",
		"skills.experience.list",
		"skills.experience.request",
		"symphony.graph_status",
		"symphony.graph",
	}
	for _, method := range methods {
		if !ForwardReqMethods[method] {
			t.Errorf("ForwardReqMethods 缺少 %q", method)
		}
		if !ForwardNoLocalHandlerMethods[method] {
			t.Errorf("ForwardNoLocalHandlerMethods 缺少 %q", method)
		}
	}
}

// TestForwardTables_16_11cSkills 16.11c 四方法必须两张表都登记。
func TestForwardTables_16_11cSkills(t *testing.T) {
	methods := []string{
		"skills.pack_member.install",
		"skills.files.list",
		"skills.files.get",
		"skills.versions.list",
	}
	for _, method := range methods {
		if !ForwardReqMethods[method] {
			t.Errorf("ForwardReqMethods 缺少 %q", method)
		}
		if !ForwardNoLocalHandlerMethods[method] {
			t.Errorf("ForwardNoLocalHandlerMethods 缺少 %q", method)
		}
	}
}
