# Vendored Prometheus remote-write protobuf bindings
#
# Copied from github.com/prometheus/prometheus v0.313.1 (Apache-2.0):
#   prompb/types.pb.go
#   prompb/remote.pb.go
#
# Kept in-repo so we do not depend on the full prometheus module (~supply-chain
# and binary weight) just to Unmarshal WriteRequest messages.
