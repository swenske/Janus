package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/grpc"

	pb "github.com/swenske/Janus/gen/janus/v1beta1"
)

func init() {
	register(&Tool{
		Name: "node_version",
		Description: "A node's Janus version - the one its active slot runs -, HAProxy version and branch, kernel, extensions, Secure Boot, " +
			"and what its other slot holds (not running: what a rollback would boot).",
		Effect: Read, RPCs: []string{pb.SystemService_Version_FullMethodName},
		Schema: schema(nodeProp, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			n, u, err := env.Node(a.Node)
			if err != nil {
				return "", err
			}
			var v *pb.VersionResponse
			err = doNode(ctx, n, u, pb.SystemService_Version_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				v, err = sys(cc).Version(ctx, empty)
				return err
			})
			if err != nil {
				return "", err
			}
			return VersionText(n.Name, v), nil
		},
	})
}

// VersionText is a node's version as sentences, the running one first:
// a model given the JSON took the other slot's version - the last
// "version" in it - for the one running, and an extension's version
// for Janus's.
func VersionText(name string, v *pb.VersionResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s runs Janus %s", name, or(v.GetVersion(), "(version not reported)"))
	if s := v.GetActiveSlot(); s != "" {
		fmt.Fprintf(&b, ", from its active slot %s", s)
	} else {
		b.WriteString(", not booted from an A/B slot (a development node or a container: no slots, no update)")
	}
	b.WriteString(".")
	if v.GetArch() != "" {
		fmt.Fprintf(&b, " Architecture %s.", v.GetArch())
	}
	b.WriteString("\n")
	if h := v.GetHaproxy(); h.GetVersion() != "" || h.GetVariant() != "" {
		fmt.Fprintf(&b, "HAProxy %s%s.\n", or(h.GetVersion(), "(version not reported)"), component(h, "branch"))
	}
	if k := v.GetKernel(); k.GetVersion() != "" {
		fmt.Fprintf(&b, "Kernel %s%s.\n", k.GetVersion(), component(k, "track"))
	} else if v.GetKernelVersion() != "" {
		fmt.Fprintf(&b, "Kernel %s.\n", v.GetKernelVersion())
	}
	if len(v.GetExtensions()) == 0 {
		b.WriteString("Extensions: none.\n")
	} else {
		var ext []string
		for _, e := range v.GetExtensions() {
			ext = append(ext, strings.TrimSpace(e.GetName()+" "+e.GetVersion()))
		}
		fmt.Fprintf(&b, "Extensions (each with its own version, not Janus's): %s.\n", strings.Join(ext, ", "))
	}
	switch v.GetSecureBoot() {
	case pb.SecureBoot_SECURE_BOOT_ON:
		b.WriteString("Secure Boot: on.\n")
	case pb.SecureBoot_SECURE_BOOT_OFF:
		b.WriteString("Secure Boot: off (a UEFI boot that enforces nothing).\n")
	case pb.SecureBoot_SECURE_BOOT_NO_UEFI:
		b.WriteString("Secure Boot: not a UEFI boot (a container or a BIOS boot).\n")
	}
	if id := v.GetSchematicId(); id != "" {
		fmt.Fprintf(&b, "Image schematic %s.\n", id)
	}
	if o := v.GetInactiveSlot(); o != nil && o.GetSlot() != "" {
		fmt.Fprintf(&b, "Its other slot, %s, is not running: ", o.GetSlot())
		switch {
		case o.GetError() != "":
			fmt.Fprintf(&b, "its image can't be told (%s).", o.GetError())
		case o.GetVersion() == "":
			b.WriteString("it doesn't say what it holds.")
		default:
			fmt.Fprintf(&b, "it holds Janus %s", o.GetVersion())
			if h := o.GetHaproxy(); h.GetVersion() != "" {
				fmt.Fprintf(&b, ", HAProxy %s", h.GetVersion())
			}
			if k := o.GetKernel(); k.GetVersion() != "" {
				fmt.Fprintf(&b, ", kernel %s", k.GetVersion())
			}
			b.WriteString(" - what a rollback would boot, or the release an update replaced.")
		}
		b.WriteString("\n")
	}
	if n := v.GetSlotBytes(); n > 0 {
		fmt.Fprintf(&b, "Each slot holds %d MiB.\n", n>>20)
	}
	if v.GetGoVersion() != "" {
		fmt.Fprintf(&b, "janusd built with %s.\n", v.GetGoVersion())
	}
	return strings.TrimSpace(b.String())
}

func component(c *pb.ImageComponent, kind string) string {
	var parts []string
	if c.GetVariant() != "" {
		parts = append(parts, kind+" "+c.GetVariant())
	}
	switch {
	case c.GetPinned():
		parts = append(parts, "pinned by the image's schematic")
	case c.GetReleaseDefault():
		parts = append(parts, "the release's default")
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
