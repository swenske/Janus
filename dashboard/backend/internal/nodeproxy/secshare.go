package nodeproxy

import "github.com/swenske/Janus/internal/pki"

// SecuritySharing is the Controller passing one node's security blocks
// on to the others (dashboard/backend: security_share.go): the name a
// node's audit shows for the blocks it received.
var SecuritySharing = User{Name: "security-sharing", Perms: []Perm{{Role: pki.RoleOperator}}}

// SecurityLists is the Controller giving the nodes the address lists they
// don't fetch themselves (dashboard/backend: security_lists.go).
var SecurityLists = User{Name: "security-lists", Perms: []Perm{{Role: pki.RoleOperator}}}
