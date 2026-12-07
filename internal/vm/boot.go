package vm

// BootABI versions the persistent disk/guest boot contract, independently of the
// sbxr release and control protocol. Bump it when a guest cannot boot the existing disk layout.
const BootABI = 1
