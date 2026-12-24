# Presupuestos y cuotas

Los presupuestos limitan el gasto de una organización, un equipo o un miembro. Una vez alcanzado un límite, las nuevas solicitudes a la API se bloquean.

> Los presupuestos solo se aplican a los proveedores en modo **Pago por uso**. Los proveedores en modo suscripción tienen sus propios límites de plan.

## Jerarquía de presupuestos

Los presupuestos funcionan en varios niveles:

| Nivel | Descripción |
| --- | --- |
| Organización | Presupuesto global de la organización |
| Miembro | Presupuesto personal de un miembro en la organización, todas las solicitudes incluidas |
| Miembro fuera de equipo | Presupuesto de un miembro para las solicitudes que no dirige a ningún equipo |
| Equipo | Asignación de un [equipo](../organisation/equipes.md), todos sus miembros incluidos |
| Miembro en un equipo | Presupuesto de un miembro para las solicitudes que dirige a un equipo |

Una solicitud atribuida a un equipo se comprueba contra cada nivel de su camino: el presupuesto de la organización, el del miembro, el del equipo y el del miembro en el equipo. Se rechaza en cuanto se alcanza uno de ellos. Una solicitud atribuida solo a la organización no lee los niveles de equipo. Se comprueba contra el presupuesto fuera de equipo del miembro y, cuando la organización reserva las asignaciones de sus equipos, contra lo que estas dejan de su presupuesto (véase [Reserva de las asignaciones de equipo](#reserva-de-las-asignaciones-de-equipo)).

Los presupuestos de un miembro valen para una sola organización. Un miembro de varias organizaciones tiene un presupuesto distinto en cada una.

Cada nivel puede definir un presupuesto **diario**, **mensual** y/o **anual**. Un campo vacío significa "ilimitado".

## Presupuesto efectivo

Para cada periodo, Xolo toma el **mínimo** de los presupuestos definidos:

- Si la organización tiene un presupuesto mensual de 100 € y un miembro uno de 50 € → el miembro queda limitado a 50 €/mes.
- Si el miembro no tiene presupuesto personal → usa el presupuesto de la organización.

## Reparto equitativo del presupuesto

La opción **Partager le budget équitablement** (Repartir el presupuesto equitativamente) (en los [Ajustes](../organisation/parametres.md) de la organización) divide automáticamente el presupuesto de la organización entre todos sus miembros.

**Ejemplo**: una organización con 500 €/mes y 5 miembros → cada miembro dispone de 100 €/mes.

Esta regla solo se aplica **a los miembros sin cuota individual**:

1. si un miembro tiene una cuota personal → se usa su cuota;
2. si no → se usa la cuota repartida (presupuesto de la organización ÷ número de miembros).

> El reparto se recalcula automáticamente cada vez que cambia el número de miembros.

Cuando la organización reserva las asignaciones de sus equipos, Xolo reparte el remanente, no el presupuesto completo. La parte de cada miembro limita entonces solo su gasto fuera de equipo, y solo se aplica a los miembros sin presupuesto fuera de equipo propio. Con 1000 €/mes, dos equipos a 400 € y 4 miembros, cada miembro puede gastar 50 €/mes fuera de los equipos.

Un equipo tiene la misma opción, en su página: su asignación se divide entonces entre sus miembros sin presupuesto propio en el equipo.

La división es entera y se redondea hacia abajo, a la millonésima de la unidad monetaria: repartido entre 3 miembros, un presupuesto de 1 € da 0,333333 € a cada uno. El resto no se puede gastar.

Un equipo que reparte su asignación pero ya no tiene miembros no tiene nada que dividir: una solicitud que todavía se le atribuye, por ejemplo de una aplicación vinculada, queda limitada por la asignación completa.

## Reparto entre niveles

El presupuesto de una organización limita los de sus equipos, y el de un equipo los de sus miembros, según la regla de **reparto** elegida en el nivel superior. La regla se aplica al guardar un presupuesto, tanto de un hijo como del nivel superior:

| Regla | Efecto |
| --- | --- |
| **Libre** | Ninguna restricción: solo se aplican los límites comprobados en cada solicitud. Regla por defecto de un equipo. |
| **Plafonnée** (Limitada) | Cada presupuesto hijo es como máximo igual al del nivel superior, periodo por periodo. Su suma puede superarlo. |
| **Partagée** (Repartida) | La suma de los presupuestos hijos no supera la del nivel superior, periodo por periodo: la asignación se reparte de verdad. Regla propuesta para un nuevo presupuesto de organización. |

Por lo tanto, se rechaza reducir el presupuesto de un nivel superior si los presupuestos hijos ya guardados dejan de caber en él: primero hay que reducirlos.

Un hijo sin presupuesto propio en un periodo no está limitado: sigue acotado por el nivel superior en cada solicitud.

### Reserva de las asignaciones de equipo

Las solicitudes sin equipo son habituales: el rol integrado **Miembro** da acceso a los modelos de la organización, y las aplicaciones no vinculadas a un equipo se imputan solo a la organización. Sin reserva, ese gasto consume el presupuesto que la organización prometió a sus equipos.

Cuando el presupuesto de la organización usa el reparto **Partagée** (Repartida), las asignaciones de sus equipos quedan reservadas:

- al guardar, las asignaciones de los equipos, los presupuestos fuera de equipo de los miembros y los presupuestos de las aplicaciones sin equipo suman como máximo el presupuesto de la organización. El presupuesto personal de un miembro, que cubre también su gasto en los equipos, no ocupa parte: solo queda limitado por el presupuesto de la organización;
- en cada solicitud sin equipo, Xolo compara el gasto fuera de equipo de la organización con el remanente, es decir, el presupuesto de la organización menos las asignaciones de sus equipos. Una vez alcanzado el remanente, las solicitudes sin equipo reciben un `429`, y los equipos siguen gastando su asignación. Un miembro sin presupuesto fuera de equipo, en una organización que no reparte su presupuesto, no tiene otro límite fuera de equipo que ese remanente, común a todos.

**Ejemplo**: una organización con 1000 €/mes y dos equipos a 400 €. El remanente es de 200 €. Una vez gastados 200 € fuera de los equipos, los miembros deben pasar por un equipo, y cada equipo puede seguir gastando sus 400 €.

Vincular una aplicación a un equipo, o desvincularla, mueve su presupuesto de un lado a otro de la suma, así que Xolo comprueba también ese cambio.

Una configuración guardada antes de esta regla puede superarla. La página Presupuesto de la organización lo indica, y Xolo solo rechaza los guardados que agravan el exceso.

La garantía es una asignación, no una reserva estricta. Xolo compara el gasto ya registrado: la solicitud que cruza un límite pasa, al igual que las solicitudes concurrentes mientras el contador sigue por debajo del límite, y la caché de totales admite hasta `XOLO_STORAGE_DATABASE_CACHE_QUOTA_TTL` de retraso entre réplicas.

## Consultar su propio presupuesto

Un usuario consulta su propio presupuesto en una organización con `GET /api/v1/quota?organization=<orgID>`. Esta ruta acepta las mismas autenticaciones que el proxy: token de usuario, ID token OIDC o sesión. Así, una aplicación puede mostrar a sus usuarios su consumo reenviando su ID token.

La respuesta cubre el nivel del usuario, es decir, el presupuesto que se compara con su propio contador:

- su cuota personal si la tiene (`"source": "personal"`);
- si no, su parte del presupuesto de la organización, si esta lo reparte equitativamente sin reservar las asignaciones de sus equipos (`"shared"`);
- si no, ningún presupuesto (`"none"`).

El campo `out_of_team` describe del mismo modo su presupuesto fuera de equipo, comparado solo con su gasto fuera de equipo: su presupuesto fuera de equipo si lo tiene (`"personal"`), si no su parte del remanente si la organización reserva las asignaciones de sus equipos y reparte su presupuesto (`"shared"`), si no ninguno (`"none"`).

El campo `teams` enumera los equipos de los que es miembro activo en la organización. Para un token vinculado a un equipo, solo aparece ese equipo. Cada entrada da dos presupuestos, comparados cada uno con su propio contador:

- `team`: el presupuesto del equipo, comparado con el gasto de todo el equipo;
- `member`: su presupuesto en el equipo, comparado solo con su gasto en el equipo. Es su presupuesto de miembro si lo tiene (`"member_source": "personal"`), si no su parte del presupuesto del equipo si este lo reparte equitativamente (`"shared"`), si no ninguno (`"none"`).

El campo `subscriptions` da, para cada proveedor facturado por suscripción, su parte de cada restricción del plan. Son los valores que aplica la pasarela, los mismos que los indicadores del [panel](../utilisation/tableau-de-bord.md):

- para una ventana deslizante o fija (`"kind": "rolling_window"`): su duración (`window_seconds`), su consumo y su parte en tokens (`tokens`) y en valor (`value`, en millonésimas de la moneda del proveedor), lo que le queda, la regla que produjo su parte (`mode`), el número de usuarios activos y de miembros sobre el que se calcula (`allocation`), y cuándo se libera: `resets_at` para una ventana fija, `frees_up_from` para una deslizante;
- para un límite de concurrencia (`"kind": "concurrency"`): sus solicitudes en curso y su parte de las solicitudes simultáneas;
- `exhausted` cuando el proveedor ha rechazado el plan por el momento.

Cuando no se pudo contar a los usuarios activos, `allocation.degraded` vale `true`: la pasarela reparte entonces entre todos los miembros, lo que da la parte más estrecha, y es esa la que se devuelve. Estas cifras se reutilizan durante 15 segundos como máximo, ya que calcularlas lee el consumo de cada restricción. Si una de esas lecturas falla o dura más de 10 segundos, `subscriptions_complete` vale `false`: `subscriptions` solo contiene entonces lo que se pudo leer, a veces nada, lo que no significa que la organización no tenga suscripción.

El presupuesto de la organización tiene su propio contador y no se devuelve: puede por tanto bloquear una solicitud antes que los del usuario.

Cuando el presupuesto de la organización es inferior al del usuario, las solicitudes se detienen en la cifra de la organización: `remaining` es entonces solo un límite superior, y el rechazo puede indicarse en el nivel del usuario (`User daily budget exceeded`, por ejemplo), ya que su contador se compara con el menor de los dos.

```json
{
  "organization_id": "00000000-0000-0000-0000-000000000102",
  "source": "personal",
  "currency": "EUR",
  "periods": {
    "daily":   {"budget": 1000000, "spent": 120000, "remaining": 880000, "resets_at": "2026-10-14T00:00:00+02:00"},
    "monthly": {"budget": null, "spent": 2400000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
    "yearly":  {"budget": null, "spent": 9800000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
  },
  "out_of_team": {
    "source": "none",
    "periods": {
      "daily":   {"budget": null, "spent": 40000, "remaining": null, "resets_at": "2026-10-14T00:00:00+02:00"},
      "monthly": {"budget": null, "spent": 900000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
      "yearly":  {"budget": null, "spent": 3100000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
    }
  }
}
```

Los importes están en millonésimas de la unidad monetaria. `budget` y `remaining` valen `null` cuando el periodo es ilimitado, y `remaining` nunca baja de cero. `spent` cuenta el gasto del usuario en la organización desde el inicio del periodo, sin el uso cubierto por una suscripción. Los periodos siguen la zona horaria del servidor.

La organización se elige en este orden:

1. la del token, para un token vinculado a una organización;
2. si no, el parámetro `organization`;
3. si no, su organización activa más antigua. Una persona que pertenece a varias organizaciones indica la que quiere en el parámetro `organization`: la pasarela factura una solicitud sin token de organización a la organización que nombra su modelo.

Un usuario que no es miembro de ninguna organización recibe `400`. Si sus organizaciones no pudieron leerse, la pasarela no factura ninguna, y una llamada sin parámetro también recibe `400`: hay que pasar entonces `organization`. Una organización de la que no es miembro activo, o distinta de la del token, da `404`. Un token de aplicación recibe `403`, ya que su presupuesto es el de la aplicación. No se requiere ningún permiso: cada uno solo consulta su propio presupuesto.

`GET /api/v1/me/usage` devuelve la misma respuesta para cada una de sus organizaciones activas, en una matriz `organizations`. Un token vinculado a una organización solo ve esa, y nada si el usuario ya no es miembro. Un token de aplicación recibe `403`.

Al igual que `GET /api/v1/models`, estas dos rutas no están sujetas al límite de solicitudes por dirección IP. Las aplicaciones suelen llamarlas desde una única dirección para todos sus usuarios. Su descripción completa está en la [descripción OpenAPI de la API](../reference/api.md).

## Permisos asociados

| Acción | Permiso requerido |
| --- | --- |
| Consultar los presupuestos | `quota:read` |
| Modificar los presupuestos | `quota:write` |

Consulte el tutorial [Presupuesto](../organisation/budget.md) para los pasos a seguir.
