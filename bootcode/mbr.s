    .code16
    .intel_syntax noprefix
    .global _start
    .text
_start:
    cli
    xor ax, ax
    mov ds, ax
    mov es, ax
    mov ss, ax
    mov sp, 0x7c00
    sti
    mov si, 0x7c00
    mov di, 0x0600
    mov cx, 256
    rep movsw
    ljmp 0x0000, relocated
relocated:
    mov [drive], dl
    mov si, 0x0600 + 0x1be
    mov cx, 4
scan:
    cmp byte ptr [si], 0x80
    je found
    add si, 16
    loop scan
    jmp err
found:
    mov [partEntry], si
    mov ah, 0x41
    mov bx, 0x55aa
    mov dl, [drive]
    int 0x13
    jc chs_read
    cmp bx, 0x55aa
    jne chs_read
    mov si, [partEntry]
    mov eax, dword ptr [si+8]
    mov [dapLBA], eax
    mov dword ptr [dapLBA+4], 0
    mov word ptr [dapCount], 1
    mov word ptr [dapOff], 0x7c00
    mov word ptr [dapSeg], 0
    mov ah, 0x42
    mov dl, [drive]
    mov si, offset dap
    int 0x13
    jnc loaded
chs_read:
    mov ah, 0x08
    mov dl, [drive]
    int 0x13
    jc err
    movzx eax, dh
    inc eax
    mov [heads], eax
    movzx eax, cl
    and eax, 0x3f
    mov [spt], eax
    mov si, [partEntry]
    mov eax, dword ptr [si+8]
    xor edx, edx
    div dword ptr [spt]
    mov [tmpSec], dl
    inc byte ptr [tmpSec]
    xor edx, edx
    div dword ptr [heads]
    mov [tmpHead], dl
    mov [tmpCyl], ax
    mov ch, byte ptr [tmpCyl]
    mov cl, [tmpSec]
    mov al, byte ptr [tmpCyl+1]
    shr al, 2
    and al, 0xc0
    or cl, al
    mov dh, [tmpHead]
    mov dl, [drive]
    mov ax, 0x0201
    mov bx, 0x7c00
    int 0x13
    jc err
loaded:
    cmp word ptr [0x7c00+510], 0xaa55
    jne err
    mov dl, [drive]
    mov si, [partEntry]
    ljmp 0x0000, 0x7c00
err:
    mov al, 'M'
    call print
hang:
    cli
    hlt
    jmp hang
print:
    mov ah, 0x0e
    xor bx, bx
    int 0x10
    ret
drive:
    .byte 0
partEntry:
    .word 0
heads:
    .long 0
spt:
    .long 0
tmpSec:
    .byte 0
tmpHead:
    .byte 0
tmpCyl:
    .word 0
dap:
    .byte 16
    .byte 0
dapCount:
    .word 1
dapOff:
    .word 0x7c00
dapSeg:
    .word 0
dapLBA:
    .long 0
    .long 0
