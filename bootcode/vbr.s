    .code16
    .intel_syntax noprefix
    .global _start
    .text
_start:
    jmp start
    nop
    .fill 87, 1, 0
start:
    cli
    xor ax, ax
    mov ds, ax
    mov es, ax
    mov ss, ax
    mov sp, 0x7c00
    sti
    mov [drive], dl
    movzx eax, word ptr [0x7c0e]
    add eax, dword ptr [0x7c1c]
    mov [fatLBA], eax
    movzx ecx, byte ptr [0x7c10]
    mov edx, dword ptr [0x7c24]
    imul edx, ecx
    add eax, edx
    mov [dataLBA], eax
    mov eax, dword ptr [0x7c2c]
    mov [curClu], eax
search_loop:
    mov eax, dword ptr [curClu]
    mov bx, 0x0800
    call load_cluster
    mov ax, 0x0800
    mov es, ax
    xor di, di
    movzx bp, byte ptr [0x7c0d]
    shl bp, 4
scan_loop:
    cmp bp, 0
    je search_next
    mov al, byte ptr es:[di]
    cmp al, 0
    je search_next
    cmp al, 0xe5
    je next_entry
    mov si, offset bootmgrName
    mov cx, 11
    push di
    repe cmpsb
    pop di
    je found
next_entry:
    add di, 32
    dec bp
    jmp scan_loop
search_next:
    call advance
    jmp search_loop
found:
    movzx eax, word ptr es:[di+26]
    movzx edx, word ptr es:[di+20]
    shl edx, 16
    or eax, edx
    test eax, eax
    je next_entry
    mov [curClu], eax
    mov eax, dword ptr es:[di+28]
    mov [leftClu], eax
file_loop:
    cmp dword ptr [leftClu], 0
    je jump_bootmgr
    mov eax, dword ptr [curClu]
    mov bx, word ptr [fileSeg]
    call load_cluster
    movzx ecx, byte ptr [0x7c0d]
    shl ecx, 9
    cmp dword ptr [leftClu], ecx
    jbe jump_bootmgr
    sub dword ptr [leftClu], ecx
    movzx eax, byte ptr [0x7c0d]
    shl eax, 5
    add word ptr [fileSeg], ax
    call advance
    jmp file_loop
jump_bootmgr:
    mov dl, [drive]
    mov si, 0x7c00
    xor ax, ax
    mov ds, ax
    ljmp 0x0800, 0x0000
advance:
    mov eax, dword ptr [curClu]
    call next_cluster
    mov [curClu], eax
    cmp eax, 0x0ffffff8
    jae err
    ret
err:
    cli
hang:
    hlt
    jmp hang

# read_chunk: EAX=LBA, CX=count (<=127), BX=dest segment (offset 0).
read_chunk:
    mov word ptr [dapCount], cx
    mov word ptr [dapSeg], bx
    mov [dapLBA], eax
    mov ah, 0x42
    mov dl, [drive]
    mov si, offset dap
    int 0x13
    jc err
    ret

# load_cluster: EAX=cluster, BX=dest segment. Tail-calls read_chunk.
load_cluster:
    movzx edx, byte ptr [0x7c0d]
    sub eax, 2
    imul eax, edx
    add eax, dword ptr [dataLBA]
    mov ecx, edx
    jmp read_chunk

# next_cluster: EAX=cluster in, EAX=next cluster out (low 28 bits).
next_cluster:
    mov edx, eax
    shl edx, 2
    mov eax, edx
    shr eax, 9
    add eax, dword ptr [fatLBA]
    mov cx, 1
    mov bx, 0x0600
    push edx
    call read_chunk
    pop edx
    and edx, 511
    mov bx, dx
    mov ax, 0x0600
    mov es, ax
    mov eax, dword ptr es:[bx]
    and eax, 0x0fffffff
    ret

drive:
    .byte 0
fatLBA:
    .long 0
dataLBA:
    .long 0
curClu:
    .long 0
leftClu:
    .long 0
fileSeg:
    .word 0x0800
bootmgrName:
    .ascii "BOOTMGR    "
dap:
    .byte 16
    .byte 0
dapCount:
    .word 0
dapOff:
    .word 0
dapSeg:
    .word 0
dapLBA:
    .long 0
    .long 0
